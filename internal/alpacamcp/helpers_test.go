package alpacamcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// testClientOrderID is the client order ID the server makes for an order sent
// without one, in tests.
const testClientOrderID = "mcp-test-id"

func init() { newClientOrderID = func() string { return testClientOrderID } }

// recorded is one request received by the fake Alpaca API.
type recorded struct {
	Method string
	Path   string // escaped path
	Query  url.Values
	Header http.Header
	Body   map[string]any
}

// fakeAlpaca is an httptest server that records requests and replies with a
// canned status and body.
type fakeAlpaca struct {
	*httptest.Server
	mu       sync.Mutex
	requests []recorded
	status   int
	body     string
}

func newFakeAlpaca(t *testing.T) *fakeAlpaca {
	t.Helper()
	f := &fakeAlpaca{status: 200, body: `{"ok":true}`}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		rec := recorded{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.Query(), Header: r.Header.Clone()}
		if len(data) > 0 {
			_ = json.Unmarshal(data, &rec.Body)
		}
		f.mu.Lock()
		f.requests = append(f.requests, rec)
		status, body := f.status, f.body
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAlpaca) reply(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

func (f *fakeAlpaca) last(t *testing.T) recorded {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		t.Fatal("no request reached the fake Alpaca API")
	}
	return f.requests[len(f.requests)-1]
}

func (f *fakeAlpaca) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func testConfig(baseURL string) Config {
	return Config{
		APIKey:         "test-key",
		SecretKey:      "test-secret",
		Paper:          true,
		TradingBaseURL: baseURL,
		DataBaseURL:    baseURL,
		UserAgent:      DefaultUserAgent(),
	}
}

var fixedNow = time.Date(2026, 3, 10, 15, 30, 0, 0, time.UTC)

// connect builds a server and returns a client session connected to it in
// memory.
func connect(t *testing.T, cfg Config, opts Options) *mcp.ClientSession {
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
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() {
		cs.Close()
		ss.Wait()
	})
	return cs
}

func listTools(t *testing.T, cs *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	out := map[string]*mcp.Tool{}
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatalf("listing tools: %v", err)
		}
		out[tool.Name] = tool
	}
	return out
}

// call invokes a tool and returns the envelope's data and the error flag,
// checking the envelope along the way.
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	env, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("%s: structured content is %T, want object", name, res.StructuredContent)
	}
	sec, ok := env[SecurityKey].(map[string]any)
	if !ok {
		t.Fatalf("%s: missing %s in %v", name, SecurityKey, env)
	}
	if sec["tool_name"] != name || sec["trust"] != "untrusted_tool_output" {
		t.Fatalf("%s: bad security block %v", name, sec)
	}
	if res.Meta[WrappedMarker] != true {
		t.Errorf("%s: missing %s meta", name, WrappedMarker)
	}
	if len(res.Content) != 1 {
		t.Fatalf("%s: want one text content block, got %d", name, len(res.Content))
	}
	data, _ := env[DataKey].(map[string]any)
	return data, res.IsError
}

func errorMessage(data map[string]any) string {
	e, _ := data["error"].(map[string]any)
	s, _ := e["message"].(string)
	return s
}

// errorField returns the argument an invalid_arguments error names.
func errorField(data map[string]any) string {
	e, _ := data["error"].(map[string]any)
	if e["code"] != "invalid_arguments" {
		return ""
	}
	s, _ := e["field"].(string)
	return s
}

// fakeDocs is a DocsCaller that records calls and returns a canned result.
type fakeDocs struct {
	mu     sync.Mutex
	calls  []docsCall
	result *mcp.CallToolResult
	err    error
}

type docsCall struct {
	Name string
	Args map[string]any
}

func (f *fakeDocs) CallTool(_ context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, docsCall{name, args})
	if f.err != nil {
		return nil, f.err
	}
	if f.result != nil {
		return f.result, nil
	}
	b, _ := json.Marshal(map[string]any{"upstream_tool": name, "arguments": args})
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil
}
