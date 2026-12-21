package alpacamcp

import (
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Every tool that is not read only has a policy, every policy names a real
// tool, and the hints a client sees are the policy's.
func TestEveryWriteToolHasAPolicy(t *testing.T) {
	tools := listTools(t, connect(t, testConfig("http://127.0.0.1:1"), Options{}))
	for name, tool := range tools {
		a := tool.Annotations
		p, has := writePolicies[name]
		if a == nil {
			t.Errorf("%s has no annotations", name)
			continue
		}
		if !a.ReadOnlyHint && !has {
			t.Errorf("%s changes state but has no entry in writePolicies", name)
		}
		if has {
			if a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint != p.Destructive || a.IdempotentHint != p.Idempotent {
				t.Errorf("%s: hints %+v do not match its policy %+v", name, a, p)
			}
			if strings.TrimSpace(p.Why) == "" {
				t.Errorf("%s: policy gives no reason", name)
			}
		}
	}
	for name := range writePolicies {
		if tools[name] == nil {
			t.Errorf("writePolicies has %s, which is not a tool", name)
		}
	}
}

func TestNewWriteEndpointNeedsAPolicy(t *testing.T) {
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if _, err := policyFor("new_mutation", m, "New"); err == nil || !strings.Contains(err.Error(), "writePolicies") {
			t.Errorf("%s without a policy: err = %v", m, err)
		}
	}
	a, err := policyFor("new_lookup", http.MethodGet, "New")
	if err != nil || !a.ReadOnlyHint {
		t.Errorf("GET: %+v, %v", a, err)
	}
}

// The list of tools that wait for approval changes only on purpose.
func TestApprovalList(t *testing.T) {
	var got []string
	for name, p := range writePolicies {
		if p.Approval != "" {
			got = append(got, name)
		}
	}
	sort.Strings(got)
	want := []string{
		"cancel_all_orders",
		"close_all_positions",
		"close_position",
		"create_locate",
		"do_not_exercise_options_position",
		"exercise_options_position",
		"place_crypto_order",
		"place_option_order",
		"place_stock_order",
		"replace_order_by_id",
		"update_account_config",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tools that need approval:\n got %v\nwant %v", got, want)
	}
	// The ones that may not be idempotent: a repeat can do more.
	for _, name := range []string{"close_position", "close_all_positions", "replace_order_by_id",
		"exercise_options_position", "place_stock_order", "create_locate"} {
		if writePolicies[name].Idempotent {
			t.Errorf("%s must not claim to be idempotent", name)
		}
	}
}

// The tools that newly need approval ask, say what they will do, and send
// nothing when declined.
func TestNewlyGatedToolsAsk(t *testing.T) {
	routes := map[string]routeReply{
		"GET /v2/orders":                        {200, `[{"symbol":"AAPL","type":"stop"},{"symbol":"MSFT","type":"limit"},{"symbol":"AAPL","type":"trailing_stop"}]`},
		"GET /v2/account/configurations":        {200, `{"no_shorting":false,"max_margin_multiplier":"4","suspend_trade":false}`},
		"GET /v2/positions/AAPL250321C00150000": {200, `{"symbol":"AAPL250321C00150000","qty":"3"}`},
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
		want []string
	}{
		{"cancel_all_orders", map[string]any{}, []string{
			"Cancel ALL open orders.", "3 open order(s), for AAPL, MSFT.", "2 of them are stop or trailing-stop orders"}},
		{"do_not_exercise_options_position", map[string]any{"symbol_or_contract_id": "AAPL250321C00150000"}, []string{
			"Do NOT exercise option contract AAPL250321C00150000", "its value can be lost", "You hold 3 contract(s)"}},
		{"update_account_config", map[string]any{"no_shorting": true, "max_margin_multiplier": "1", "suspend_trade": true}, []string{
			"- max_margin_multiplier: from 4 to 1.", "- no_shorting: from false to true.", "New orders will be blocked"}},
		{"create_locate", map[string]any{"symbol": "TSLA", "qty": 300, "limit_price": "0.05"}, []string{
			"borrow 300 shares of TSLA", "at most $0.05 per share, so at most $15.00 in all"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			fake := newRoutedAlpaca(t, routes)
			el := &elicitRecorder{response: &mcp.ElicitResult{Action: "decline"}}
			cs := connectWith(t, confirmConfig(fake.URL), Options{}, &mcp.ClientOptions{ElicitationHandler: el.handle}, nil)
			data, isErr := call(t, cs, tc.tool, tc.args)
			if !isErr || len(fake.writes()) != 0 || el.count() != 1 {
				t.Fatalf("declined: isError=%v writes=%d prompts=%d %v", isErr, len(fake.writes()), el.count(), data)
			}
			p := el.last(t)
			for _, w := range tc.want {
				if !strings.Contains(p.Message, w) {
					t.Errorf("prompt lacks %q:\n%s", w, p.Message)
				}
			}
			schema, _ := p.RequestedSchema.(map[string]any)
			props, _ := schema["properties"].(map[string]any)
			box, _ := props[confirmField].(map[string]any)
			if box["title"] != writePolicies[tc.tool].Approval {
				t.Errorf("checkbox title = %v", box["title"])
			}
		})
	}
}

// A tool without approval runs at once, even for a client that can ask.
func TestUngatedWriteToolRunsWithoutAsking(t *testing.T) {
	fake := newRoutedAlpaca(t, map[string]routeReply{"DELETE /v2/orders/o-1": {204, ``}})
	el := &elicitRecorder{response: accept()}
	cs := connectWith(t, confirmConfig(fake.URL), Options{}, &mcp.ClientOptions{ElicitationHandler: el.handle}, nil)
	if data, isErr := call(t, cs, "cancel_order_by_id", map[string]any{"order_id": "o-1"}); isErr {
		t.Fatalf("cancel failed: %v", data)
	}
	if el.count() != 0 || len(fake.writes()) != 1 {
		t.Errorf("prompts=%d writes=%d, want 0 and 1", el.count(), len(fake.writes()))
	}
}
