// Acceptance tests from the independent review of bace6b6 (AGENT-HANDOFF.md,
// Appendix A), added as each finding is fixed. They use a local, in-memory
// HTTP transport: nothing leaves the process.
package alpacamcp

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const reviewURL = "https://mock.invalid"

type reviewBroker struct {
	writes atomic.Int32
}

func (b *reviewBroker) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.Method != http.MethodGet {
		b.writes.Add(1)
	}
	status, data := 200, `{"id":"mock","status":"accepted"}`
	switch req.Method + " " + req.URL.Path {
	case "GET /v2/positions":
		data = `[{"symbol":"AAPL","qty":"5","market_value":"850"}]`
	case "GET /v2/positions/AAPL":
		data = `{"symbol":"AAPL","qty":"5","side":"long","market_value":"850"}`
	case "DELETE /v2/positions":
		status, data = 207, `[{"symbol":"AAPL","status":403,"body":{"message":"rejected"}}]`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(data))}, nil
}

func (b *reviewBroker) options() Options { return Options{HTTPClient: &http.Client{Transport: b}} }

func TestReviewValidPartialClose(t *testing.T) {
	b := new(reviewBroker)
	cs := connect(t, testConfig(reviewURL), b.options())
	_, failed := call(t, cs, "close_position", map[string]any{"symbol_or_asset_id": "AAPL", "qty": 1})
	if failed || b.writes.Load() != 1 {
		t.Fatalf("valid close with confirmation disabled: isError=%v writes=%d", failed, b.writes.Load())
	}
}

func TestReviewUnknownSizeCannotBecomeFullClose(t *testing.T) {
	b := new(reviewBroker)
	el := &elicitRecorder{response: accept()}
	cs := connectWith(t, confirmConfig(reviewURL), b.options(), &mcp.ClientOptions{ElicitationHandler: el.handle}, nil)
	_, failed := call(t, cs, "close_position", map[string]any{"symbol_or_asset_id": "AAPL", "quantity": 1})
	if !failed || el.count() != 0 || b.writes.Load() != 0 {
		t.Fatalf("reject unknown field before asking or writing: isError=%v prompts=%d writes=%d", failed, el.count(), b.writes.Load())
	}
}

func TestReviewExactLimitShown(t *testing.T) {
	b := new(reviewBroker)
	el := &elicitRecorder{response: &mcp.ElicitResult{Action: "decline"}}
	cs := connectWith(t, confirmConfig(reviewURL), b.options(), &mcp.ClientOptions{ElicitationHandler: el.handle}, nil)
	call(t, cs, "place_crypto_order", map[string]any{"symbol": "DOGE/USD", "side": "buy", "qty": "10000", "type": "limit", "limit_price": "0.1234"})
	if msg := el.last(t).Message; !strings.Contains(msg, "0.1234") {
		t.Errorf("missing exact limit in %q", msg)
	}
	if b.writes.Load() != 0 {
		t.Fatal("declined order reached broker")
	}
}

func TestReviewLiveRequiresConfirmation(t *testing.T) {
	b := new(reviewBroker)
	cfg := confirmConfig(reviewURL)
	cfg.Paper = false // simulated live mode, all HTTP stays in memory
	cs := connect(t, cfg, b.options())
	_, failed := call(t, cs, "place_stock_order", map[string]any{"symbol": "AAPL", "side": "buy", "qty": "1", "type": "limit", "limit_price": "170"})
	if !failed || b.writes.Load() != 0 {
		t.Fatalf("client lacks forms: isError=%v writes=%d", failed, b.writes.Load())
	}
}

func TestReviewPartialCloseIsNotIdempotent(t *testing.T) {
	b := new(reviewBroker)
	cs := connect(t, testConfig(reviewURL), b.options())
	if a := listTools(t, cs)["close_position"].Annotations; a != nil && a.IdempotentHint {
		t.Error("repeating a one-share close can submit a second closing order")
	}
}

func TestReviewAllClosesRejected(t *testing.T) {
	b := new(reviewBroker)
	cs := connect(t, testConfig(reviewURL), b.options())
	data, failed := call(t, cs, "close_all_positions", map[string]any{})
	if !failed || b.writes.Load() != 1 {
		t.Errorf("all items rejected in HTTP 207: isError=%v writes=%d data=%v", failed, b.writes.Load(), data)
	}
}
