package alpacamcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// routedAlpaca is a fake Alpaca API with a canned reply per "METHOD path".
// Unknown routes return {"ok":true}.
type routedAlpaca struct {
	*httptest.Server
	mu       sync.Mutex
	routes   map[string]routeReply
	requests []recorded
}

type routeReply struct {
	status int
	body   string
}

func newRoutedAlpaca(t *testing.T, routes map[string]routeReply) *routedAlpaca {
	t.Helper()
	f := &routedAlpaca{routes: routes}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		rec := recorded{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.Query(), Header: r.Header.Clone()}
		if len(data) > 0 {
			_ = json.Unmarshal(data, &rec.Body)
		}
		f.mu.Lock()
		f.requests = append(f.requests, rec)
		reply, ok := f.routes[r.Method+" "+r.URL.Path]
		f.mu.Unlock()
		if !ok {
			reply = routeReply{200, `{"ok":true}`}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.status)
		_, _ = io.WriteString(w, reply.body)
	}))
	t.Cleanup(f.Close)
	return f
}

// writes counts requests that change something (anything but GET).
func (f *routedAlpaca) writes() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

// lockedBuffer is a bytes.Buffer safe for concurrent log writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// elicitRecorder answers confirmation prompts and records them.
type elicitRecorder struct {
	mu       sync.Mutex
	prompts  []*mcp.ElicitParams
	response *mcp.ElicitResult
}

func (e *elicitRecorder) handle(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.prompts = append(e.prompts, req.Params)
	return e.response, nil
}

func (e *elicitRecorder) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.prompts)
}

func (e *elicitRecorder) last(t *testing.T) *mcp.ElicitParams {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.prompts) == 0 {
		t.Fatal("no confirmation prompt was shown")
	}
	return e.prompts[len(e.prompts)-1]
}

func accept() *mcp.ElicitResult {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}
}

// connectWith is connect with client and session options.
// connectWith connects a client to a new server over in-memory transports.
// wrap, if given, wraps the server's transport (for the message log).
func connectWith(t *testing.T, cfg Config, opts Options, copts *mcp.ClientOptions, sopts *mcp.ClientSessionOptions, wrap ...func(mcp.Transport) mcp.Transport) *mcp.ClientSession {
	t.Helper()
	if opts.Now == nil {
		opts.Now = func() time.Time { return fixedNow }
	}
	if opts.Docs == nil {
		opts.Docs = &fakeDocs{}
	}
	srv, err := NewServer(cfg, opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	var serverTransport mcp.Transport = st
	for _, w := range wrap {
		serverTransport = w(serverTransport)
	}
	ss, err := srv.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, copts).Connect(ctx, ct, sopts)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() {
		cs.Close()
		ss.Wait()
	})
	return cs
}

func confirmConfig(baseURL string) Config {
	cfg := testConfig(baseURL)
	cfg.ConfirmOrders = true
	return cfg
}

var aaplTrade = map[string]routeReply{
	"GET /v2/stocks/trades/latest": {200, `{"trades":{"AAPL":{"p":190.00,"s":100}}}`},
	"POST /v2/orders":              {200, `{"id":"o-1","status":"accepted"}`},
}

// batchRoutes is aaplTrade plus a 207 reply, with every item accepted, for
// each batch tool.
var batchRoutes = map[string]routeReply{
	"GET /v2/stocks/trades/latest": aaplTrade["GET /v2/stocks/trades/latest"],
	"POST /v2/orders":              aaplTrade["POST /v2/orders"],
	"DELETE /v2/positions":         {207, `[{"symbol":"AAPL","status":200,"body":{"id":"o-2","status":"accepted"}}]`},
	"DELETE /v2/orders":            {207, `[{"id":"o-1","status":200}]`},
}

var buy500 = map[string]any{"symbol": "AAPL", "side": "buy", "qty": "500"}

func TestConfirmAcceptPlacesOrder(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
	}{
		{"input required (2026-07-28)", ""},
		{"mid-call elicitation (2025-11-25)", "2025-11-25"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newRoutedAlpaca(t, aaplTrade)
			el := &elicitRecorder{response: accept()}
			cs := connectWith(t, confirmConfig(fake.URL), Options{},
				&mcp.ClientOptions{ElicitationHandler: el.handle},
				&mcp.ClientSessionOptions{ProtocolVersion: tc.version})

			if tc.version != "" {
				if got := cs.InitializeResult().ProtocolVersion; got != tc.version {
					t.Fatalf("negotiated %q, want %q", got, tc.version)
				}
			}
			data, isErr := call(t, cs, "place_stock_order", buy500)
			if isErr {
				t.Fatalf("order failed: %v", data)
			}
			if data["id"] != "o-1" {
				t.Errorf("result = %v, want the order", data)
			}
			if el.count() != 1 {
				t.Fatalf("prompts = %d, want 1", el.count())
			}
			p := el.last(t)
			for _, want := range []string{"[PAPER]", "Buy 500 AAPL at market", "about $95,000", "last trade $190.00"} {
				if !strings.Contains(p.Message, want) {
					t.Errorf("prompt %q lacks %q", p.Message, want)
				}
			}
			if p.Mode != "form" {
				t.Errorf("mode = %q, want form", p.Mode)
			}
			w := fake.writes()
			if len(w) != 1 || w[0].Path != "/v2/orders" || w[0].Body["qty"] != "500" {
				t.Fatalf("writes = %+v, want one POST /v2/orders for 500", w)
			}
		})
	}
}

func TestConfirmRefusalsSendNothing(t *testing.T) {
	for name, resp := range map[string]*mcp.ElicitResult{
		"decline":       {Action: "decline"},
		"cancel":        {Action: "cancel"},
		"confirm false": {Action: "accept", Content: map[string]any{"confirm": false}},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newRoutedAlpaca(t, aaplTrade)
			el := &elicitRecorder{response: resp}
			cs := connectWith(t, confirmConfig(fake.URL), Options{}, &mcp.ClientOptions{ElicitationHandler: el.handle}, nil)
			data, isErr := call(t, cs, "place_stock_order", buy500)
			if !isErr || !strings.Contains(errorMessage(data), "declined") {
				t.Fatalf("result = %v (isError %v), want a refusal", data, isErr)
			}
			if w := fake.writes(); len(w) != 0 {
				t.Fatalf("writes = %+v, want none", w)
			}
		})
	}
}

// rawClient returns a session whose client declares elicitation but handles
// the multi-round-trip loop itself, so tests can send any retry params.
func rawClient(t *testing.T, cfg Config, opts Options) *mcp.ClientSession {
	el := &elicitRecorder{response: accept()}
	return connectWith(t, cfg, opts, &mcp.ClientOptions{
		ElicitationHandler: el.handle,
		MultiRoundTrip:     &mcp.MultiRoundTripOptions{Disabled: true},
	}, nil)
}

func rawCall(t *testing.T, cs *mcp.ClientSession, p *mcp.CallToolParams) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), p)
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	return res
}

func acceptResponses() mcp.InputResponseMap {
	return mcp.InputResponseMap{confirmInputID: accept()}
}

func TestConfirmCannotBeSkipped(t *testing.T) {
	clock := fixedNow
	var clockMu sync.Mutex
	now := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }
	fake := newRoutedAlpaca(t, aaplTrade)
	cs := rawClient(t, confirmConfig(fake.URL), Options{Now: now})

	first := rawCall(t, cs, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500})
	if !first.NeedsInput() || first.RequestState == "" || first.InputRequests[confirmInputID] == nil {
		t.Fatalf("first call: want an input-required result with state, got %+v", first)
	}
	state := first.RequestState

	mustAsk := func(name string, p *mcp.CallToolParams) {
		t.Helper()
		if res := rawCall(t, cs, p); !res.NeedsInput() {
			t.Errorf("%s: want a new prompt, got %+v", name, res)
		}
		if w := fake.writes(); len(w) != 0 {
			t.Fatalf("%s: writes = %+v, want none", name, w)
		}
	}

	mustAsk("answer without state", &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500,
		InputResponses: acceptResponses()})
	mustAsk("forged signature", &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500,
		InputResponses: acceptResponses(), RequestState: state[:strings.LastIndex(state, ".")+1] + "AAAA"})
	mustAsk("state for other args", &mcp.CallToolParams{Name: "place_stock_order",
		Arguments:      map[string]any{"symbol": "AAPL", "side": "buy", "qty": "5000"},
		InputResponses: acceptResponses(), RequestState: state})
	mustAsk("state for another tool", &mcp.CallToolParams{Name: "place_crypto_order", Arguments: buy500,
		InputResponses: acceptResponses(), RequestState: state})

	// The genuine retry places the order once.
	if res := rawCall(t, cs, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500,
		InputResponses: acceptResponses(), RequestState: state}); res.NeedsInput() || res.IsError {
		t.Fatalf("genuine retry: got %+v", res)
	}
	if n := len(fake.writes()); n != 1 {
		t.Fatalf("writes = %d, want 1", n)
	}

	// Replaying the same state asks again.
	if res := rawCall(t, cs, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500,
		InputResponses: acceptResponses(), RequestState: state}); !res.NeedsInput() {
		t.Errorf("replay: want a new prompt, got %+v", res)
	}

	// An expired state asks again.
	fresh := rawCall(t, cs, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500})
	clockMu.Lock()
	clock = clock.Add(confirmStateTTL + time.Second)
	clockMu.Unlock()
	if res := rawCall(t, cs, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500,
		InputResponses: acceptResponses(), RequestState: fresh.RequestState}); !res.NeedsInput() {
		t.Errorf("expired: want a new prompt, got %+v", res)
	}
	if n := len(fake.writes()); n != 1 {
		t.Fatalf("writes = %d, want still 1", n)
	}
}

func TestEveryMoneyMovingToolAsks(t *testing.T) {
	fake := newRoutedAlpaca(t, map[string]routeReply{
		"GET /v2/orders/o-9":                    {200, `{"id":"o-9","side":"buy","qty":"10","symbol":"AAPL","type":"limit","limit_price":"190"}`},
		"GET /v2/positions/TSLA":                {200, `{"symbol":"TSLA","qty":"3","side":"long","market_value":"750.00"}`},
		"GET /v2/positions":                     {200, `[{"symbol":"TSLA","market_value":"750.00"},{"symbol":"AAPL","market_value":"1900.00"}]`},
		"GET /v2/positions/AAPL250321C00150000": {200, `{"symbol":"AAPL250321C00150000","qty":"2"}`},
	})
	el := &elicitRecorder{response: &mcp.ElicitResult{Action: "decline"}}
	cs := connectWith(t, confirmConfig(fake.URL), Options{}, &mcp.ClientOptions{ElicitationHandler: el.handle}, nil)

	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"place_stock_order", map[string]any{"symbol": "AAPL", "side": "sell", "qty": "2", "type": "limit", "limit_price": "200"},
			"Sell 2 AAPL limit at $200.00"},
		{"place_crypto_order", map[string]any{"symbol": "BTC/USD", "side": "buy", "notional": "1500"}, "Buy $1,500.00 of BTC/USD"},
		{"place_option_order", map[string]any{"symbol": "AAPL250321C00150000", "side": "buy", "qty": "2", "type": "limit", "limit_price": "3.20"},
			"about $640.00"},
		{"place_option_order", map[string]any{"qty": "1", "type": "limit", "limit_price": "-1.10", "legs": []any{
			map[string]any{"symbol": "AAPL250321C00150000", "ratio_qty": "1", "side": "buy"},
			map[string]any{"symbol": "AAPL250321C00160000", "ratio_qty": "1", "side": "sell"},
		}}, "limit net credit $1.10"},
		{"replace_order_by_id", map[string]any{"order_id": "o-9", "qty": 20}, "Replace order o-9 (Buy 10 AAPL limit at $190.00): qty → 20"},
		{"close_position", map[string]any{"symbol_or_asset_id": "TSLA", "percentage": 50}, "Close 50% of your TSLA position"},
		{"close_all_positions", map[string]any{"cancel_orders": true}, "Total market value about $2,650"},
		{"exercise_options_position", map[string]any{"symbol_or_contract_id": "AAPL250321C00150000"}, "You hold 2 contract(s)"},
	}
	for i, tc := range cases {
		data, isErr := call(t, cs, tc.tool, tc.args)
		if !isErr || !strings.Contains(errorMessage(data), "declined") {
			t.Errorf("%s: result = %v, want a refusal", tc.tool, data)
		}
		if el.count() != i+1 {
			t.Fatalf("%s: prompts = %d, want %d", tc.tool, el.count(), i+1)
		}
		if msg := el.last(t).Message; !strings.Contains(msg, tc.want) {
			t.Errorf("%s: prompt %q lacks %q", tc.tool, msg, tc.want)
		}
	}
	if w := fake.writes(); len(w) != 0 {
		t.Fatalf("writes = %+v, want none", w)
	}

	// Tools that do not move money never ask.
	before := el.count()
	call(t, cs, "get_orders", nil)
	call(t, cs, "cancel_order_by_id", map[string]any{"order_id": "o-9"})
	if el.count() != before {
		t.Errorf("ungated tools prompted %d time(s)", el.count()-before)
	}
}

func TestConfirmSkippedWhenClientCannotAsk(t *testing.T) {
	fake := newRoutedAlpaca(t, aaplTrade)
	logs := &lockedBuffer{}
	cs := connect(t, confirmConfig(fake.URL), Options{Logger: slog.New(slog.NewTextHandler(logs, nil))})
	if _, isErr := call(t, cs, "place_stock_order", buy500); isErr {
		t.Fatal("order failed")
	}
	if n := len(fake.writes()); n != 1 {
		t.Fatalf("writes = %d, want 1", n)
	}
	if !strings.Contains(logs.String(), "without human confirmation") {
		t.Errorf("no warning logged: %q", logs.String())
	}
}

// On a live account the server never runs a gated tool unconfirmed because
// the client cannot ask; on paper it still does, with a warning.
func TestConfirmRequiredOnLiveAccounts(t *testing.T) {
	formsOnly := &mcp.ClientOptions{ElicitationHandler: (&elicitRecorder{response: accept()}).handle}
	urlOnly := &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}},
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: "accept"}, nil
		},
	}
	for _, tc := range []struct {
		name   string
		paper  bool
		client *mcp.ClientOptions
		writes int
		code   string
	}{
		{"live, no elicitation", false, nil, 0, "confirmation_unavailable"},
		{"live, links only", false, urlOnly, 0, "confirmation_unavailable"},
		{"live, forms, confirmed", false, formsOnly, 1, ""},
		{"paper, no elicitation", true, nil, 1, ""},
	} {
		for _, tool := range []struct {
			name string
			args map[string]any
		}{
			{"place_stock_order", buy500},
			{"close_position", map[string]any{"symbol_or_asset_id": "AAPL", "qty": "1"}},
			{"close_all_positions", map[string]any{}},
			{"exercise_options_position", map[string]any{"symbol_or_contract_id": "AAPL250321C00150000"}},
			{"do_not_exercise_options_position", map[string]any{"symbol_or_contract_id": "AAPL250321C00150000"}},
			{"cancel_all_orders", map[string]any{}},
			{"update_account_config", map[string]any{"no_shorting": true}},
			{"create_locate", map[string]any{"symbol": "TSLA", "qty": 100}},
		} {
			t.Run(tc.name+"/"+tool.name, func(t *testing.T) {
				fake := newRoutedAlpaca(t, batchRoutes)
				cfg := confirmConfig(fake.URL)
				cfg.Paper = tc.paper
				cs := connectWith(t, cfg, Options{}, tc.client, nil)
				data, isErr := call(t, cs, tool.name, tool.args)
				if n := len(fake.writes()); n != tc.writes {
					t.Fatalf("writes = %d, want %d (%v)", n, tc.writes, data)
				}
				e, _ := data["error"].(map[string]any)
				if tc.code != "" && (!isErr || e["code"] != tc.code || !strings.Contains(errorMessage(data), "nothing was sent")) {
					t.Errorf("want %s, got isError=%v %v", tc.code, isErr, data)
				}
				if tc.code == "" && isErr {
					t.Errorf("unexpected error %v", data)
				}
			})
		}
	}
}

func TestConfirmOff(t *testing.T) {
	fake := newRoutedAlpaca(t, aaplTrade)
	el := &elicitRecorder{response: &mcp.ElicitResult{Action: "decline"}}
	cs := connectWith(t, testConfig(fake.URL), Options{}, &mcp.ClientOptions{ElicitationHandler: el.handle}, nil)
	if _, isErr := call(t, cs, "place_stock_order", buy500); isErr {
		t.Fatal("order failed")
	}
	if el.count() != 0 {
		t.Errorf("prompted %d time(s) with confirmations off", el.count())
	}
	if strings.Contains(listTools(t, cs)["place_stock_order"].Description, "confirm") {
		t.Error("description mentions confirmation while it is off")
	}
}

func TestConfirmEstimateUnavailable(t *testing.T) {
	fake := newRoutedAlpaca(t, map[string]routeReply{
		"GET /v2/stocks/trades/latest": {500, `{"message":"boom"}`},
	})
	el := &elicitRecorder{response: accept()}
	cs := connectWith(t, confirmConfig(fake.URL), Options{}, &mcp.ClientOptions{ElicitationHandler: el.handle}, nil)
	if _, isErr := call(t, cs, "place_stock_order", buy500); isErr {
		t.Fatal("order failed")
	}
	if msg := el.last(t).Message; !strings.Contains(msg, estimateUnavailable) {
		t.Errorf("prompt %q lacks %q", msg, estimateUnavailable)
	}
	if n := len(fake.writes()); n != 1 {
		t.Fatalf("writes = %d, want 1", n)
	}
}

func TestConfirmDescriptionsAndConfig(t *testing.T) {
	cs := connect(t, confirmConfig("http://127.0.0.1:1"), Options{})
	tools := listTools(t, cs)
	for name, p := range writePolicies {
		if p.Approval == "" {
			if strings.Contains(tools[name].Description, "confirm before") {
				t.Errorf("%s needs no approval but its description says it does", name)
			}
			continue
		}
		if !strings.HasSuffix(tools[name].Description, confirmDescriptionNote) {
			t.Errorf("%s: description %q lacks the confirmation note", name, tools[name].Description)
		}
	}
	if strings.Contains(tools["get_orders"].Description, "confirm before") {
		t.Error("get_orders description mentions confirmation")
	}

	t.Setenv("ALPACA_CONFIRM_ORDERS", "")
	if cfg, err := ConfigFromEnv(); err != nil || !cfg.ConfirmOrders {
		t.Errorf("confirmations should be on by default (err %v)", err)
	}
	t.Setenv("ALPACA_CONFIRM_ORDERS", "false")
	if cfg, err := ConfigFromEnv(); err != nil || cfg.ConfirmOrders {
		t.Errorf("ALPACA_CONFIRM_ORDERS=false should turn confirmations off (err %v)", err)
	}

	bad := confirmConfig("")
	bad.ConfirmKey = "not base64!"
	if _, err := NewServer(bad, Options{Docs: &fakeDocs{}}); err == nil {
		t.Error("an invalid ALPACA_MCP_CONFIRM_KEY should be rejected")
	}
}

func TestUSD(t *testing.T) {
	for in, want := range map[string]string{
		"95000": "$95,000", "1234567.8": "$1,234,568", "190": "$190.00", "3.2": "$3.20", "-1.1": "-$1.10", "": "$?",
	} {
		if got := usd(in); got != want {
			t.Errorf("usd(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestConfirmStateBoundToCaller checks that, with sign-in on, an approval
// given to one user or client cannot authorize a call by another. The HTTP
// version of this test is in cmd/alpaca-mcp-server.
func TestConfirmStateBoundToCaller(t *testing.T) {
	g, err := newConfirmGate(nil, func() time.Time { return fixedNow }, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err != nil {
		t.Fatal(err)
	}
	alice := signin.Caller{User: "user-alice", Client: "https://claude.ai/oauth/claude-code-client-metadata"}
	argsHash := hashArgs(buy500)
	state, err := g.sign("place_stock_order", argsHash, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.verify(state, "place_stock_order", argsHash, alice); err != nil {
		t.Fatalf("same caller: %v", err)
	}
	for name, other := range map[string]signin.Caller{
		"another user":            {User: "user-bob", Client: alice.Client},
		"another client":          {User: alice.User, Client: "https://opencode.ai/oauth/opencode/client.json"},
		"no sign-in (stdio, off)": {},
	} {
		if _, err := g.verify(state, "place_stock_order", argsHash, other); !errors.Is(err, errStateCaller) {
			t.Errorf("%s: verify = %v, want errStateCaller", name, err)
		}
	}
	// A state issued without sign-in is not accepted from a signed-in caller.
	anon, _ := g.sign("place_stock_order", argsHash, signin.Caller{})
	if _, err := g.verify(anon, "place_stock_order", argsHash, alice); !errors.Is(err, errStateCaller) {
		t.Errorf("anonymous state for a signed-in caller: %v, want errStateCaller", err)
	}
}
