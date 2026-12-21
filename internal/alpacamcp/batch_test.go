package alpacamcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// batchBroker answers the batch DELETE with a fixed reply, in memory.
type batchBroker struct {
	status int
	body   string
	err    error
	writes atomic.Int32
}

func (b *batchBroker) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.Method == http.MethodGet {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
	}
	b.writes.Add(1)
	if b.err != nil {
		return nil, b.err
	}
	return &http.Response{StatusCode: b.status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(b.body))}, nil
}

// connectAudited connects a client to a server with the audit log on, and
// returns the client and the log.
func connectAudited(t *testing.T, b *batchBroker) (*mcp.ClientSession, *lockedBuffer) {
	t.Helper()
	srv, err := NewServer(testConfig("https://mock.invalid"), Options{HTTPClient: &http.Client{Transport: b}, Docs: &fakeDocs{}})
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	srv.AddReceivingMiddleware(signin.AuditMiddleware(slog.New(slog.NewTextHandler(logs, nil))))
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close(); ss.Wait() })
	return cs, logs
}

func TestBatchOutcomes(t *testing.T) {
	order := func(sym string) string {
		return fmt.Sprintf(`{"symbol":%q,"status":200,"body":{"id":"o-%s","status":"accepted","symbol":%q}}`, sym, sym, sym)
	}
	refused := func(sym string) string {
		return fmt.Sprintf(`{"symbol":%q,"status":403,"body":{"code":40310000,"message":"insufficient qty available for order"}}`, sym)
	}
	for _, tc := range []struct {
		name    string
		tool    string
		status  int
		body    string
		err     error
		isError bool
		outcome string // in _meta, and in the payload of a batch reply
		audit   string
		counts  [3]int // accepted, rejected, unknown
		message string
	}{
		{"all accepted", "close_all_positions", 207, "[" + order("AAPL") + "," + order("MSFT") + "]",
			nil, false, OutcomeAccepted, "ok", [3]int{2, 0, 0}, "not that the position is closed"},
		{"all rejected", "close_all_positions", 207, "[" + refused("AAPL") + "]",
			nil, true, OutcomeRejected, "tool_error", [3]int{0, 1, 0}, "Do not call close_all_positions again"},
		{"mixed", "close_all_positions", 207, "[" + order("AAPL") + "," + refused("MSFT") + "]",
			nil, false, OutcomeMixed, "mixed", [3]int{1, 1, 0}, "Rejected: MSFT"},
		{"item status unknown", "close_all_positions", 207, `[` + order("AAPL") + `,{"symbol":"MSFT","status":500},{"symbol":"TSLA"}]`,
			nil, false, OutcomeUnknown, "unknown", [3]int{1, 0, 2}, "not known (MSFT, TSLA)"},
		{"only unknown", "close_all_positions", 207, `[{"symbol":"MSFT","status":502}]`,
			nil, true, OutcomeUnknown, "unknown", [3]int{0, 0, 1}, "do not call close_all_positions again"},
		{"empty", "close_all_positions", 207, `[]`,
			nil, false, OutcomeNothingToDo, "ok", [3]int{0, 0, 0}, "no open position"},
		{"malformed", "close_all_positions", 207, `{"ok":true}`,
			nil, true, OutcomeUnknown, "unknown", [3]int{0, 0, 0}, "could not be read"},
		{"request refused", "close_all_positions", 422, `{"code":40010001,"message":"cancel_orders must be true or false"}`,
			nil, true, OutcomeRejected, "tool_error", [3]int{}, "HTTP 422"},
		{"server error", "close_all_positions", 500, `{"code":50010000,"message":"internal server error occurred"}`,
			nil, true, OutcomeUnknown, "unknown", [3]int{}, "HTTP 500, which does not say"},
		{"timeout", "close_all_positions", 0, ``,
			context.DeadlineExceeded, true, OutcomeUnknown, "unknown", [3]int{}, "answer was lost (timeout)"},
		{"cancel mixed", "cancel_all_orders", 207, `[{"id":"o-1","status":200},{"id":"o-2","status":422}]`,
			nil, false, OutcomeMixed, "mixed", [3]int{1, 1, 0}, "Rejected: o-2"},
		{"cancel all accepted", "cancel_all_orders", 207, `[{"id":"o-1","status":200}]`,
			nil, false, OutcomeAccepted, "ok", [3]int{1, 0, 0}, "can still fill"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &batchBroker{status: tc.status, body: tc.body, err: tc.err}
			cs, logs := connectAudited(t, b)
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: map[string]any{}})
			if err != nil {
				t.Fatal(err)
			}
			if b.writes.Load() != 1 {
				t.Errorf("writes = %d, want exactly 1 (no retry)", b.writes.Load())
			}
			if res.IsError != tc.isError {
				t.Errorf("isError = %v, want %v", res.IsError, tc.isError)
			}
			var env map[string]any
			_ = json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &env)
			data, _ := env[DataKey].(map[string]any)
			msg := fmt.Sprint(data["message"], errorMessage(data))
			if !strings.Contains(msg, tc.message) {
				t.Errorf("message lacks %q: %s", tc.message, msg)
			}
			if strings.Contains(strings.ToLower(msg), "retry") {
				t.Errorf("message suggests a retry: %s", msg)
			}
			if got, _ := res.Meta[signin.OutcomeMetaKey].(string); got != tc.outcome {
				t.Errorf("_meta outcome = %q, want %q", got, tc.outcome)
			}
			if _, batch := data["counts"]; batch {
				if data["outcome"] != tc.outcome {
					t.Errorf("payload outcome = %v", data["outcome"])
				}
				c, _ := data["counts"].(map[string]any)
				got := [3]int{}
				for i, k := range []string{OutcomeAccepted, OutcomeRejected, OutcomeUnknown} {
					n, _ := c[k].(float64)
					got[i] = int(n)
				}
				if got != tc.counts {
					t.Errorf("counts = %v, want %v", got, tc.counts)
				}
			}
			line := logs.String()
			if !strings.Contains(line, "tool="+tc.tool) || !strings.Contains(line, "outcome="+tc.audit+" ") {
				t.Errorf("audit line lacks outcome=%s:\n%s", tc.audit, line)
			}
			if _, batch := data["counts"]; batch && !strings.Contains(line, fmt.Sprintf("items_accepted=%d items_rejected=%d items_unknown=%d",
				tc.counts[0], tc.counts[1], tc.counts[2])) {
				t.Errorf("audit line lacks the counts:\n%s", line)
			}
			for _, secret := range []string{"o-AAPL", "insufficient qty", "MSFT"} {
				if strings.Contains(line, secret) {
					t.Errorf("audit line holds %q:\n%s", secret, line)
				}
			}
		})
	}
}

// Each item keeps its symbol, HTTP status, order ID and error.
func TestBatchKeepsItemDetail(t *testing.T) {
	b := &batchBroker{status: 207, body: `[{"symbol":"AAPL","status":200,"body":{"id":"o-9","status":"accepted"}},` +
		`{"symbol":"MSFT","status":403,"body":{"code":40310000,"message":"insufficient qty"}}]`}
	cs, _ := connectAudited(t, b)
	data, _ := call(t, cs, "close_all_positions", map[string]any{})
	results, _ := data["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("results = %v", data["results"])
	}
	ok, _ := results[0].(map[string]any)
	bad, _ := results[1].(map[string]any)
	if ok["symbol"] != "AAPL" || ok["order_id"] != "o-9" || ok["order_status"] != "accepted" || fmt.Sprint(ok["http_status"]) != "200" || ok["outcome"] != OutcomeAccepted {
		t.Errorf("accepted item = %v", ok)
	}
	if bad["symbol"] != "MSFT" || bad["error"] != "insufficient qty" || bad["error_code"] != "40310000" || bad["outcome"] != OutcomeRejected {
		t.Errorf("rejected item = %v", bad)
	}
}
