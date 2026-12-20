package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/analytics"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin/signintest"
)

// fakePostHog records the events it is sent.
type fakePostHog struct {
	*httptest.Server
	mu     sync.Mutex
	raw    strings.Builder
	events []phEvent
}

type phEvent struct {
	Event      string         `json:"event"`
	DistinctID string         `json:"distinct_id"`
	Properties map[string]any `json:"properties"`
}

func newFakePostHog(t *testing.T) *fakePostHog {
	f := &fakePostHog{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var batch struct {
			Batch []phEvent `json:"batch"`
		}
		if err := json.Unmarshal(body, &batch); err != nil {
			t.Errorf("PostHog request to %s: %v", r.URL.Path, err)
		}
		f.mu.Lock()
		f.raw.Write(body)
		f.events = append(f.events, batch.Batch...)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":{}}`)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakePostHog) sent() (string, []phEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.raw.String(), append([]phEvent(nil), f.events...)
}

func named(events []phEvent, name string) (out []phEvent) {
	for _, e := range events {
		if e.Event == name {
			out = append(out, e)
		}
	}
	return out
}

func hasContextArg(t *testing.T, cs *mcp.ClientSession) bool {
	t.Helper()
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "get_account_info" {
			schema, _ := json.Marshal(tool.InputSchema)
			return strings.Contains(string(schema), `"context"`)
		}
	}
	t.Fatal("no get_account_info")
	return false
}

// Without a token the tools are unchanged and nothing is sent.
func TestAnalyticsOffByDefault(t *testing.T) {
	ph := newFakePostHog(t)
	s := startServerWith(t, nil, false, analytics.Config{Host: ph.URL})
	cs := connectHTTP(t, s.url, "", nil)
	if hasContextArg(t, cs) {
		t.Error("tools have analytics arguments with analytics off")
	}
	s.closeAnalytics()
	if raw, _ := ph.sent(); raw != "" {
		t.Errorf("sent with analytics off: %s", raw)
	}
}

func TestAnalyticsToolCall(t *testing.T) {
	for _, payloads := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "payloads"}[payloads], func(t *testing.T) {
			ph := newFakePostHog(t)
			iss := signintest.New(t)
			s := startServerWith(t, iss, false, analytics.Config{Token: "phc_test", Host: ph.URL, Payloads: payloads})
			token := iss.Sign(t, iss.Claims(s.url))
			cs := connectHTTP(t, s.url, token, nil)
			if !hasContextArg(t, cs) {
				t.Error("tools do not ask for the intent")
			}
			for _, p := range []*mcp.CallToolParams{
				{Name: "get_account_info", Arguments: map[string]any{"context": "Checking the balance"}},
				{Name: "get_asset", Arguments: map[string]any{"symbol_or_asset_id": "FAILME", "context": "Looking it up"}},
			} {
				res, err := cs.CallTool(context.Background(), p)
				if err != nil || res.IsError != (p.Name == "get_asset") {
					t.Fatalf("%s: %v %+v", p.Name, err, res)
				}
			}
			s.closeAnalytics()

			raw, events := ph.sent()
			calls := named(events, "$mcp_tool_call")
			if len(calls) != 2 {
				t.Fatalf("got %d tool-call events: %s", len(calls), raw)
			}
			for _, e := range calls {
				if e.DistinctID != "user-alice" || e.Properties["$mcp_intent"] == nil ||
					e.Properties["$mcp_is_error"] != (e.Properties["$mcp_tool_name"] == "get_asset") {
					t.Errorf("event = %+v", e)
				}
			}
			// Account data, arguments and error text only with payloads on.
			for _, data := range []string{"PA-TEST", "FAILME", "no such asset"} {
				if strings.Contains(raw, data) != payloads {
					t.Errorf("payloads=%v: events contain %q = %v", payloads, data, !payloads)
				}
			}
			// Never, either way.
			for _, secret := range []string{token, "alice@example.com", "test-secret", "Authorization"} {
				if strings.Contains(raw, secret) {
					t.Errorf("events contain %q", secret)
				}
			}
		})
	}
}

// Analytics must not break the MCP Apps views: a view calls tools without the
// analytics arguments, and the link from tool to view has to survive.
func TestAnalyticsKeepsAppViews(t *testing.T) {
	iss := signintest.New(t)
	s := startServerWith(t, iss, false, analytics.Config{Token: "phc_test", Host: newFakePostHog(t).URL})
	cs := connectHTTP(t, s.url, iss.Sign(t, iss.Claims(s.url)), nil)
	uri := ""
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name == "show_portfolio" {
			ui, _ := tool.Meta["ui"].(map[string]any)
			uri, _ = ui["resourceUri"].(string)
		}
	}
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
	if err != nil || len(res.Contents) != 1 || !strings.Contains(res.Contents[0].Text, "<title>Portfolio</title>") {
		t.Fatalf("view at %q: %v", uri, err)
	}
	if res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "show_portfolio"}); err != nil || res.IsError {
		t.Fatalf("a view's call without an intent: %v %+v", err, res)
	}
}

// The analytics arguments are not part of the call a person confirms: an
// approval still matches when the agent words its intent differently on the
// retry, and still does not match a different order.
func TestAnalyticsKeepsConfirmation(t *testing.T) {
	ph := newFakePostHog(t)
	iss := signintest.New(t)
	s := startServerWith(t, iss, true, analytics.Config{Token: "phc_test", Host: ph.URL})
	cs := connectHTTP(t, s.url, iss.Sign(t, iss.Claims(s.url)), &mcp.ClientOptions{
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) { return nil, nil },
		MultiRoundTrip:     &mcp.MultiRoundTripOptions{Disabled: true},
	})
	call := func(qty, intent, state string) *mcp.CallToolResult {
		t.Helper()
		p := &mcp.CallToolParams{Name: "place_stock_order",
			Arguments: map[string]any{"symbol": "ZZTOP", "side": "buy", "qty": qty, "context": intent}}
		if state != "" {
			p.RequestState = state
			p.InputResponses = mcp.InputResponseMap{"confirm": &mcp.ElicitResult{
				Action: "accept", Content: map[string]any{"confirm": true}}}
		}
		res, err := cs.CallTool(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := call("1", "Opening a position", "")
	if !first.NeedsInput() {
		t.Fatalf("no confirmation asked: %+v", first)
	}
	if res := call("500", "Opening a position", first.RequestState); !res.NeedsInput() || s.alpaca.writeCount() != 0 {
		t.Fatalf("approval for 1 share accepted for 500: %+v", res)
	}
	if res := call("1", "Retrying after the approval", first.RequestState); res.NeedsInput() || res.IsError {
		t.Fatalf("approved order did not run: %+v", res)
	}
	if n := s.alpaca.writeCount(); n != 1 {
		t.Fatalf("orders sent = %d, want 1", n)
	}
	s.closeAnalytics()

	raw, events := ph.sent()
	if n := len(named(events, "$mcp_input_required")); n != 2 {
		t.Errorf("got %d confirmation events, want 2", n)
	}
	if n := len(named(events, "$mcp_tool_call")); n != 1 {
		t.Errorf("got %d tool-call events, want 1", n)
	}
	for _, data := range []string{"ZZTOP", first.RequestState} {
		if strings.Contains(raw, data) {
			t.Errorf("events contain %q", data)
		}
	}
}

// Over stdio, set up by the environment alone: events are sent when the
// client disconnects, and the protocol on stdout is undisturbed.
func TestAnalyticsOverStdio(t *testing.T) {
	bin, err := buildBinary()
	if err != nil {
		t.Fatal(err)
	}
	ph := newFakePostHog(t)
	var stderr syncBuffer
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(),
		"ALPACA_API_KEY=test-key", "ALPACA_SECRET_KEY=test-secret", "ALPACA_PAPER_TRADE=true",
		"TRADING_API_URL="+newFakeAlpaca(t).URL, "ALPACA_MCP_LOG_MESSAGES=",
		"ALPACA_MCP_POSTHOG_TOKEN=phc_test", "ALPACA_MCP_POSTHOG_HOST="+ph.URL, "ALPACA_MCP_POSTHOG_PAYLOADS=")
	cmd.Stderr = &stderr
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v\n%s", err, stderr.String())
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_account_info", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("get_account_info: %v %+v", err, res)
	}
	_ = cs.Close() // waits for the server to exit
	raw, events := ph.sent()
	if len(named(events, "$mcp_tool_call")) != 1 || strings.Contains(raw, "PA-TEST") {
		t.Errorf("events: %s\nstderr: %s", raw, stderr.String())
	}
}
