package alpacamcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// reply is one scripted answer of orderBroker. With err set, the request is
// recorded as received and then the answer is lost.
type reply struct {
	status int
	body   string
	err    error
}

// orderBroker is an in-memory Alpaca that answers order submissions and
// lookups from a script.
type orderBroker struct {
	mu       sync.Mutex
	post     reply
	lookups  []reply // answered in turn; the last one repeats
	other    reply
	posts    []map[string]any
	lookedUp []string
	onPost   func() // runs while the order is "in flight"
}

func (b *orderBroker) RoundTrip(req *http.Request) (*http.Response, error) {
	var body map[string]any
	if req.Body != nil {
		data, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(data, &body)
		req.Body.Close()
	}
	b.mu.Lock()
	var r reply
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/v2/orders":
		b.posts = append(b.posts, body)
		r = b.post
	case req.Method == http.MethodGet && req.URL.Path == "/v2/orders:by_client_order_id":
		b.lookedUp = append(b.lookedUp, req.URL.Query().Get("client_order_id"))
		r = reply{404, `{"message":"order not found"}`, nil}
		if len(b.lookups) > 0 {
			r = b.lookups[0]
			if len(b.lookups) > 1 {
				b.lookups = b.lookups[1:]
			}
		}
	default:
		r = b.other
		if r.status == 0 && r.err == nil {
			r = reply{200, `{}`, nil}
		}
	}
	onPost := b.onPost
	b.mu.Unlock()
	if onPost != nil && req.Method == http.MethodPost {
		onPost()
	}
	if r.err != nil {
		return nil, r.err
	}
	return &http.Response{StatusCode: r.status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(r.body))}, nil
}

func (b *orderBroker) counts() (posts, lookups int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.posts), len(b.lookedUp)
}

func order(status string) string {
	return fmt.Sprintf(`{"id":"o-1","client_order_id":%q,"status":%q,"symbol":"AAPL"}`, testClientOrderID, status)
}

var errReset = errors.New("read tcp 127.0.0.1:5000: connection reset by peer")

func TestOrderOutcomes(t *testing.T) {
	buy := map[string]any{"symbol": "AAPL", "side": "buy", "qty": "1"}
	for _, tc := range []struct {
		name    string
		post    reply
		replies []reply
		isError bool
		outcome string
		lookups int
		message string // in the message
		lookup  string // the error's lookup field
	}{
		{"accepted", reply{200, order("accepted"), nil}, nil, false, OutcomeAccepted, 0, "", ""},
		{"filled at once", reply{200, order("filled"), nil}, nil, false, OutcomeFilled, 0, "", ""},
		{"refused (422)", reply{422, `{"code":42210000,"message":"qty must be > 0"}`, nil}, nil,
			true, OutcomeRejected, 0, "API rejected the order", ""},
		{"refused (403)", reply{403, `{"message":"insufficient buying power"}`, nil}, nil,
			true, OutcomeRejected, 0, "API rejected the order", ""},
		{"accepted, answer lost", reply{0, "", errReset}, []reply{{200, order("accepted"), nil}},
			false, OutcomeAccepted, 1, "found it", ""},
		{"filled, answer lost", reply{0, "", context.DeadlineExceeded}, []reply{{200, order("filled"), nil}},
			false, OutcomeFilled, 1, "found it", ""},
		{"502, not found yet", reply{502, `<html>Bad Gateway</html>`, nil}, nil,
			true, OutcomeUnknown, 1, "HTTP 502, which does not say", "not_found"},
		{"504, found", reply{504, ``, nil}, []reply{{200, order("new"), nil}},
			false, OutcomeAccepted, 1, "found it", ""},
		{"timeout, lookup fails", reply{0, "", context.DeadlineExceeded}, []reply{{500, `{}`, nil}},
			true, OutcomeUnknown, 1, "answer was lost (timeout)", "failed"},
		{"no connection", reply{0, "", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}, nil,
			true, OutcomeNotSent, 0, "nothing was sent", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &orderBroker{post: tc.post, lookups: tc.replies}
			cs := connect(t, testConfig("https://mock.invalid"), Options{HTTPClient: &http.Client{Transport: b}})
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy})
			if err != nil {
				t.Fatal(err)
			}
			posts, lookups := b.counts()
			if posts != 1 || lookups != tc.lookups {
				t.Fatalf("posts=%d lookups=%d, want 1 and %d", posts, lookups, tc.lookups)
			}
			if b.posts[0]["client_order_id"] != testClientOrderID {
				t.Errorf("order sent without the client order ID: %v", b.posts[0])
			}
			if res.IsError != tc.isError {
				t.Errorf("isError = %v, want %v", res.IsError, tc.isError)
			}
			if got := res.Meta[signin.OutcomeMetaKey]; got != tc.outcome {
				t.Errorf("_meta outcome = %v, want %s", got, tc.outcome)
			}
			data := resultData(t, res)
			msg := fmt.Sprint(data["message"]) + errorMessage(data)
			if !strings.Contains(msg, tc.message) {
				t.Errorf("message lacks %q: %s", tc.message, msg)
			}
			if strings.Contains(strings.ToLower(msg), "retry") || strings.Contains(msg, "safely") {
				t.Errorf("message promises a safe retry: %s", msg)
			}
			if e, ok := data["error"].(map[string]any); ok {
				if e["outcome"] != tc.outcome || e["client_order_id"] != testClientOrderID {
					t.Errorf("error lacks outcome %s or the client order ID: %v", tc.outcome, e)
				}
				if tc.lookup != "" && e["lookup"] != tc.lookup {
					t.Errorf("lookup = %v, want %s", e["lookup"], tc.lookup)
				}
				if tc.outcome == OutcomeUnknown && e["code"] != "outcome_unknown" {
					t.Errorf("code = %v", e["code"])
				}
			} else if tc.lookups > 0 {
				if data["client_order_id"] != testClientOrderID || data["order"] == nil {
					t.Errorf("found order not returned: %v", data)
				}
			}
		})
	}
}

// The order first not found shows up later. The server sent it once, and
// the model finds it with the client order ID it was given.
func TestDelayedLookup(t *testing.T) {
	b := &orderBroker{post: reply{0, "", errReset},
		lookups: []reply{{404, `{"message":"order not found"}`, nil}, {200, order("filled"), nil}}}
	cs := connect(t, testConfig("https://mock.invalid"), Options{HTTPClient: &http.Client{Transport: b}})
	data, isErr := call(t, cs, "place_stock_order", map[string]any{"symbol": "AAPL", "side": "buy", "qty": "1"})
	e, _ := data["error"].(map[string]any)
	if !isErr || e["outcome"] != OutcomeUnknown || e["lookup"] != "not_found" ||
		!strings.Contains(errorMessage(data), "does not mean it was not placed") {
		t.Fatalf("first answer: %v", data)
	}
	id, _ := e["client_order_id"].(string)
	got, isErr := call(t, cs, "get_order_by_client_id", map[string]any{"client_order_id": id})
	if isErr || got["status"] != "filled" {
		t.Fatalf("lookup: %v", got)
	}
	if posts, _ := b.counts(); posts != 1 {
		t.Errorf("posts = %d, want 1", posts)
	}
}

// The caller's own client order ID is sent as given, also after approval,
// and returned when the answer is lost.
func TestClientOrderIDKept(t *testing.T) {
	b := &orderBroker{post: reply{502, ``, nil}}
	el := &elicitRecorder{response: accept()}
	cs := connectWith(t, confirmConfig("https://mock.invalid"), Options{HTTPClient: &http.Client{Transport: b}},
		&mcp.ClientOptions{ElicitationHandler: el.handle}, nil)
	data, _ := call(t, cs, "place_stock_order", map[string]any{"symbol": "AAPL", "side": "buy", "qty": "1", "client_order_id": "mine-7"})
	if el.count() != 1 || len(b.posts) != 1 || b.posts[0]["client_order_id"] != "mine-7" {
		t.Fatalf("prompts=%d posts=%v", el.count(), b.posts)
	}
	e, _ := data["error"].(map[string]any)
	if e["client_order_id"] != "mine-7" || b.lookedUp[0] != "mine-7" || !strings.Contains(errorMessage(data), "mine-7") {
		t.Errorf("error = %v, looked up %v", e, b.lookedUp)
	}
}

// A call the client cancels while the order is in flight is unknown: the
// server neither looks it up with a dead context nor sends it again.
func TestCancelledWhileInFlight(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	b := &orderBroker{onPost: cancel}
	b.post = reply{0, "", context.Canceled}
	c := newAPIClient("https://mock.invalid", testConfig("https://mock.invalid"), &http.Client{Transport: b})
	got, failed := postOrder(ctx, c, map[string]any{"symbol": "AAPL", "side": "buy", "qty": "1"})
	o := got.(outcomeResult)
	e := o.payload.(map[string]any)["error"].(map[string]any)
	if !failed || o.outcome != OutcomeUnknown || e["reason"] != "cancelled" {
		t.Errorf("got %v %v", o.outcome, e)
	}
	if posts, lookups := b.counts(); posts != 1 || lookups != 0 {
		t.Errorf("posts=%d lookups=%d, want 1 and 0", posts, lookups)
	}
}

// Other write tools report unknown outcomes too, with the way to check.
func TestWriteToolUnknownOutcome(t *testing.T) {
	b := &orderBroker{other: reply{504, ``, nil}}
	cs := connect(t, testConfig("https://mock.invalid"), Options{HTTPClient: &http.Client{Transport: b}})
	data, isErr := call(t, cs, "replace_order_by_id", map[string]any{"order_id": "o-1", "qty": "2"})
	e, _ := data["error"].(map[string]any)
	if !isErr || e["outcome"] != OutcomeUnknown || e["code"] != "outcome_unknown" ||
		!strings.Contains(errorMessage(data), "replaced_by names the new order") {
		t.Errorf("replace: %v", data)
	}
	b.other = reply{422, `{"message":"order is not open"}`, nil}
	data, _ = call(t, cs, "cancel_order_by_id", map[string]any{"order_id": "o-1"})
	if e, _ := data["error"].(map[string]any); e["outcome"] != OutcomeRejected {
		t.Errorf("cancel refused: %v", data)
	}
}

// No tool promises that a retry is safe.
func TestNoRetryPromise(t *testing.T) {
	for name, tool := range listTools(t, connect(t, testConfig("http://127.0.0.1:1"), Options{})) {
		raw, _ := json.Marshal(tool.InputSchema)
		for _, s := range []string{tool.Description, string(raw)} {
			if l := strings.ToLower(s); strings.Contains(l, "retry") || strings.Contains(l, "safely") {
				t.Errorf("%s promises a retry: %s", name, s)
			}
		}
	}
}

func resultData(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &env); err != nil {
		t.Fatal(err)
	}
	data, _ := env[DataKey].(map[string]any)
	return data
}
