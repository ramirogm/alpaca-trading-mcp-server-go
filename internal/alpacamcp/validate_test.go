package alpacamcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// rawBroker is an in-memory Alpaca that keeps each request's exact bytes.
type rawBroker struct {
	mu   sync.Mutex
	reqs []rawRequest
}

type rawRequest struct {
	Method, URL, Body string
}

func (b *rawBroker) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body.Close()
	}
	b.mu.Lock()
	b.reqs = append(b.reqs, rawRequest{req.Method, req.URL.RequestURI(), string(body)})
	b.mu.Unlock()
	data := `{"id":"o-1","status":"accepted"}`
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v2/positions/") {
		data = `{"symbol":"AAPL","qty":"5","side":"long","market_value":"850"}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(data))}, nil
}

func (b *rawBroker) options() Options { return Options{HTTPClient: &http.Client{Transport: b}} }

func (b *rawBroker) writes() []rawRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []rawRequest
	for _, r := range b.reqs {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

// callRaw calls a tool with arguments given as raw JSON, so numbers reach the
// server exactly as written.
func callRaw(t *testing.T, cs *mcp.ClientSession, name, args string) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	return res
}

// Wrong calls are refused before anyone is asked and before anything is
// sent, whether confirmation is on or off.
func TestWriteArgsRefusedBeforeConfirmation(t *testing.T) {
	cases := []struct {
		name, tool, args, field string
	}{
		{"misspelled size", "close_position", `{"symbol_or_asset_id":"AAPL","quantity":1}`, "quantity"},
		{"null size", "close_position", `{"symbol_or_asset_id":"AAPL","qty":null}`, "qty"},
		{"empty size", "close_position", `{"symbol_or_asset_id":"AAPL","qty":""}`, "qty"},
		{"zero size", "close_position", `{"symbol_or_asset_id":"AAPL","qty":0}`, "qty"},
		{"size in words", "close_position", `{"symbol_or_asset_id":"AAPL","qty":"one"}`, "qty"},
		{"exponent", "close_position", `{"symbol_or_asset_id":"AAPL","qty":1e3}`, "qty"},
		{"qty and percentage", "close_position", `{"symbol_or_asset_id":"AAPL","qty":1,"percentage":50}`, "percentage"},
		{"percentage over 100", "close_position", `{"symbol_or_asset_id":"AAPL","percentage":150}`, "percentage"},
		{"limit price on a market order", "place_stock_order", `{"symbol":"AAPL","side":"buy","qty":"1","limit_price":"170"}`, "limit_price"},
		{"limit order without a price", "place_stock_order", `{"symbol":"AAPL","side":"buy","qty":"1","type":"limit"}`, "limit_price"},
		{"qty and notional", "place_stock_order", `{"symbol":"AAPL","side":"buy","qty":"1","notional":"100"}`, "notional"},
		{"no size", "place_stock_order", `{"symbol":"AAPL","side":"buy"}`, "qty"},
		{"notional limit order", "place_stock_order", `{"symbol":"AAPL","side":"buy","notional":"100","type":"limit","limit_price":"1"}`, "notional"},
		{"unknown side", "place_stock_order", `{"symbol":"AAPL","side":"hold","qty":"1"}`, "side"},
		{"boolean as a string", "place_stock_order", `{"symbol":"AAPL","side":"buy","qty":"1","type":"limit","limit_price":"1","extended_hours":"true"}`, "extended_hours"},
		{"trailing stop without a trail", "place_stock_order", `{"symbol":"AAPL","side":"sell","qty":"1","type":"trailing_stop"}`, "trail_price"},
		{"negative price", "place_stock_order", `{"symbol":"AAPL","side":"buy","qty":"1","type":"limit","limit_price":"-1"}`, "limit_price"},
		{"crypto day order", "place_crypto_order", `{"symbol":"BTC/USD","side":"buy","qty":"1","time_in_force":"day"}`, "time_in_force"},
		{"stop on a multi-leg order", "place_option_order", `{"qty":"1","type":"limit","limit_price":"1","stop_price":"1","legs":[{"symbol":"A","ratio_qty":"1","side":"buy"}]}`, "stop_price"},
		{"unknown leg field", "place_option_order", `{"qty":"1","legs":[{"symbol":"A","ratio_qty":"1","qty":"5"}]}`, "legs[0].qty"},
		{"zero ratio", "place_option_order", `{"qty":"1","legs":[{"symbol":"A","ratio_qty":0}]}`, "legs[0].ratio_qty"},
		{"cancel_orders as a string", "close_all_positions", `{"cancel_orders":"true"}`, "cancel_orders"},
		{"unknown field on an ungated tool", "cancel_order_by_id", `{"order_id":"o-1","force":true}`, "force"},
	}
	for _, mode := range []string{"form", "no confirmation"} {
		for _, tc := range cases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				b := new(rawBroker)
				cfg, el := testConfig("https://mock.invalid"), &elicitRecorder{response: accept()}
				var copts *mcp.ClientOptions
				if mode == "form" {
					cfg.ConfirmOrders = true
					copts = &mcp.ClientOptions{ElicitationHandler: el.handle}
				}
				cs := connectWith(t, cfg, b.options(), copts, nil)
				res := callRaw(t, cs, tc.tool, tc.args)
				env, _ := res.StructuredContent.(map[string]any)
				data, _ := env[DataKey].(map[string]any)
				if !res.IsError || errorField(data) != tc.field {
					t.Errorf("want invalid_arguments for %q, got isError=%v %v", tc.field, res.IsError, data)
				}
				if !strings.Contains(errorMessage(data), "Nothing was sent to Alpaca") {
					t.Errorf("message %q", errorMessage(data))
				}
				if el.count() != 0 || len(b.writes()) != 0 {
					t.Errorf("prompts=%d writes=%v, want none", el.count(), b.writes())
				}
			})
		}
	}
}

// What the person approves is what is sent, digit for digit.
func TestWriteArgsSentExactly(t *testing.T) {
	cases := []struct {
		tool, args, wantURL, wantBody string
	}{
		{"close_position", `{"symbol_or_asset_id":"AAPL","qty":1}`, "/v2/positions/AAPL?qty=1", ""},
		{"close_position", `{"symbol_or_asset_id":"AAPL","percentage":"12.5"}`, "/v2/positions/AAPL?percentage=12.5", ""},
		{"close_position", `{"symbol_or_asset_id":"AAPL"}`, "/v2/positions/AAPL", ""},
		{"place_crypto_order", `{"symbol":"BTC/USD","side":"buy","qty":0.123456789123456789}`, "/v2/orders",
			`{"client_order_id":"mcp-test-id","qty":"0.123456789123456789","side":"buy","symbol":"BTC/USD","time_in_force":"gtc","type":"market"}`},
		{"place_stock_order", `{"symbol":"AAPL","side":"BUY","qty":"2","type":"Limit","limit_price":1000.49,"extended_hours":true}`, "/v2/orders",
			`{"client_order_id":"mcp-test-id","extended_hours":true,"limit_price":"1000.49","qty":"2","side":"buy","symbol":"AAPL","time_in_force":"day","type":"limit"}`},
		{"place_option_order", `{"qty":2,"type":"limit","limit_price":-0.35,"legs":[{"symbol":"A","ratio_qty":1,"side":"buy"},{"symbol":"B","ratio_qty":"2","side":"sell"}]}`, "/v2/orders",
			`{"client_order_id":"mcp-test-id","legs":[{"ratio_qty":"1","side":"buy","symbol":"A"},{"ratio_qty":"2","side":"sell","symbol":"B"}],"limit_price":"-0.35","order_class":"mleg","qty":"2","time_in_force":"day","type":"limit"}`},
	}
	for _, tc := range cases {
		t.Run(tc.tool+" "+tc.args, func(t *testing.T) {
			b := new(rawBroker)
			cs := connect(t, testConfig("https://mock.invalid"), b.options())
			if res := callRaw(t, cs, tc.tool, tc.args); res.IsError {
				t.Fatalf("refused: %v", res.StructuredContent)
			}
			w := b.writes()
			if len(w) != 1 || w[0].URL != tc.wantURL {
				t.Fatalf("writes = %+v, want one to %s", w, tc.wantURL)
			}
			if tc.wantBody == "" {
				return
			}
			var got, want any
			if err := json.Unmarshal([]byte(w[0].Body), &got); err != nil {
				t.Fatal(err)
			}
			_ = json.Unmarshal([]byte(tc.wantBody), &want)
			g, _ := json.Marshal(got)
			x, _ := json.Marshal(want)
			if string(g) != string(x) {
				t.Errorf("body\n got %s\nwant %s", w[0].Body, tc.wantBody)
			}
		})
	}
}

// The prompt shows each term exactly; only labelled estimates are rounded.
func TestPromptShowsExactTerms(t *testing.T) {
	cases := []struct {
		tool, args string
		want       []string
	}{
		{"place_crypto_order", `{"symbol":"DOGE/USD","side":"buy","qty":"10000","type":"limit","limit_price":"0.1234"}`,
			[]string{"limit at $0.1234", "Estimated cost about $1,234."}},
		{"place_stock_order", `{"symbol":"AAPL","side":"buy","qty":"1","type":"limit","limit_price":1000.49,"extended_hours":true}`,
			[]string{"limit at $1,000.49", "Extended hours allowed."}},
		{"place_stock_order", `{"symbol":"AAPL","side":"sell","qty":"1","type":"stop_limit","stop_price":"99.995","limit_price":"99.5"}`,
			[]string{"stop at $99.995, limit $99.50"}},
		{"place_stock_order", `{"symbol":"AAPL","side":"sell","qty":"1","type":"trailing_stop","trail_price":"0.25"}`,
			[]string{"trailing stop $0.25"}},
		{"place_stock_order", `{"symbol":"AAPL","side":"buy","qty":"1","type":"limit","limit_price":"10","take_profit_limit_price":"12.345","stop_loss_stop_price":"9.005"}`,
			[]string{"Take profit at $12.345.", "Stop loss at $9.005.", "Order class: bracket."}},
		{"place_option_order", `{"qty":"1","type":"limit","limit_price":"-1.105","legs":[{"symbol":"A","ratio_qty":"1","side":"buy"}]}`,
			[]string{"limit net credit $1.105"}},
		{"close_position", `{"symbol_or_asset_id":"AAPL","qty":"0.5"}`, []string{"Close 0.5 of your AAPL position."}},
		{"close_position", `{"symbol_or_asset_id":"AAPL"}`, []string{"Close all of your AAPL position."}},
	}
	for _, tc := range cases {
		t.Run(tc.args, func(t *testing.T) {
			b := new(rawBroker)
			el := &elicitRecorder{response: &mcp.ElicitResult{Action: "decline"}}
			cs := connectWith(t, confirmConfig("https://mock.invalid"), b.options(), &mcp.ClientOptions{ElicitationHandler: el.handle}, nil)
			callRaw(t, cs, tc.tool, tc.args)
			msg := el.last(t).Message
			for _, w := range tc.want {
				if !strings.Contains(msg, w) {
					t.Errorf("prompt %q lacks %q", msg, w)
				}
			}
			if len(b.writes()) != 0 {
				t.Error("declined call reached Alpaca")
			}
		})
	}
}

// The approval covers the checked values: a change to any term asks again,
// while the same terms written another way (170 for "170") do not.
func TestApprovalCoversCheckedTerms(t *testing.T) {
	b := new(rawBroker)
	cs := rawClient(t, confirmConfig("https://mock.invalid"), b.options())
	ask := func(args string, state string) *mcp.CallToolResult {
		t.Helper()
		p := &mcp.CallToolParams{Name: "place_stock_order", Arguments: json.RawMessage(args)}
		if state != "" {
			p.RequestState, p.InputResponses = state, acceptResponses()
		}
		return rawCall(t, cs, p)
	}
	first := ask(`{"symbol":"AAPL","side":"buy","qty":"1","type":"limit","limit_price":"170"}`, "")
	if !first.NeedsInput() {
		t.Fatalf("no confirmation requested: %+v", first)
	}
	if res := ask(`{"symbol":"AAPL","side":"buy","qty":"1","type":"limit","limit_price":"170.5"}`, first.RequestState); !res.NeedsInput() || len(b.writes()) != 0 {
		t.Fatalf("changed price went through on the old approval: writes=%v", b.writes())
	}
	if res := ask(`{"symbol":"AAPL","side":"buy","qty":1,"type":"limit","limit_price":170,"time_in_force":"day"}`, first.RequestState); res.NeedsInput() || res.IsError {
		t.Fatalf("same terms written another way were not accepted: %+v", res)
	}
	if w := b.writes(); len(w) != 1 || !strings.Contains(w[0].Body, `"limit_price":"170"`) {
		t.Fatalf("writes = %+v", w)
	}
}
