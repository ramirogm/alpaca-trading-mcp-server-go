package alpacamcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newTestMessageLog(w io.Writer) *MessageLog {
	l := NewMessageLog(w)
	l.now = func() time.Time { return fixedNow }
	return l
}

// compact normalizes JSON for comparison.
func compact(t *testing.T, raw []byte) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatalf("not JSON: %v: %s", err, raw)
	}
	return b.String()
}

// logEntries parses the message log's stream of indented JSON objects.
func logEntries(t *testing.T, raw string) []messageLogEntry {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	var out []messageLogEntry
	for {
		var e messageLogEntry
		if err := dec.Decode(&e); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatalf("message log is not a stream of JSON objects: %v\n%s", err, raw)
		}
		out = append(out, e)
	}
}

func find(entries []messageLogEntry, direction, kind, method string) []messageLogEntry {
	var out []messageLogEntry
	for _, e := range entries {
		if e.Direction == direction && e.Kind == kind && e.Method == method {
			out = append(out, e)
		}
	}
	return out
}

func TestMessageLogRecordsToolCall(t *testing.T) {
	fake := newRoutedAlpaca(t, map[string]routeReply{"GET /v2/clock": {200, `{"is_open":true}`}})
	logBuf := &lockedBuffer{}
	cs := connectWith(t, testConfig(fake.URL), Options{}, nil, nil, newTestMessageLog(logBuf).Transport)
	call(t, cs, "get_clock", nil)

	raw := settledLog(t, logBuf, 1)
	if !strings.Contains(raw, "\n  \"seq\": ") {
		t.Errorf("log is not indented:\n%s", raw)
	}
	entries := logEntries(t, raw)
	reqs := find(entries, clientToServer, "request", "tools/call")
	resps := find(entries, serverToClient, "response", "tools/call")
	if len(reqs) != 1 || len(resps) != 1 {
		t.Fatalf("tools/call request/response entries = %d/%d, want 1/1:\n%s", len(reqs), len(resps), raw)
	}
	if !strings.Contains(string(reqs[0].Params), `"name": "get_clock"`) {
		t.Errorf("request params = %s", reqs[0].Params)
	}
	if !strings.Contains(string(resps[0].Result), "is_open") || resps[0].DurationMS == nil {
		t.Errorf("response = %+v", resps[0])
	}
	if reqs[0].Seq >= resps[0].Seq {
		t.Errorf("request seq %d should precede response seq %d", reqs[0].Seq, resps[0].Seq)
	}
	if strings.Contains(raw, "test-secret") || strings.Contains(raw, "test-key") {
		t.Error("Alpaca credentials leaked into the message log")
	}
}

// settledLog returns the log once it holds the given number of tools/call
// responses, or after two seconds. The SDK's LoggingTransport logs a message
// after sending it, so the client can have the answer before the line is
// written.
func settledLog(t *testing.T, buf *lockedBuffer, responses int) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		raw := buf.String()
		if len(find(logEntries(t, raw), serverToClient, "response", "tools/call")) >= responses || time.Now().After(deadline) {
			return raw
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestMessageLogShowsConfirmation(t *testing.T) {
	for _, version := range []string{"", "2025-11-25"} {
		fake := newRoutedAlpaca(t, aaplTrade)
		logBuf := &lockedBuffer{}
		el := &elicitRecorder{response: accept()}
		cs := connectWith(t, confirmConfig(fake.URL), Options{},
			&mcp.ClientOptions{ElicitationHandler: el.handle}, &mcp.ClientSessionOptions{ProtocolVersion: version},
			newTestMessageLog(logBuf).Transport)
		call(t, cs, "place_stock_order", buy500)

		want := 1 // older protocol: one tools/call
		if version == "" {
			want = 2 // ask, then the retry with the answer
		}
		raw := settledLog(t, logBuf, want)
		entries := logEntries(t, raw)
		calls := find(entries, clientToServer, "request", "tools/call")
		if version == "" {
			// 2026-07-28: the server answers input_required, the client
			// calls again with the answer.
			if len(calls) != 2 {
				t.Fatalf("tools/call requests = %d, want 2 (ask, then retry with the answer):\n%s", len(calls), raw)
			}
			if !strings.Contains(string(calls[1].Params), `"inputResponses"`) {
				t.Errorf("retry params lack inputResponses: %s", calls[1].Params)
			}
			// The first response is logged as sent: the SDK's resultType
			// and an empty content list, not content: null.
			asked := find(entries, serverToClient, "response", "tools/call")
			if len(asked) != 2 {
				t.Fatalf("tools/call responses = %d, want 2:\n%s", len(asked), raw)
			}
			var first struct {
				ResultType    string          `json:"resultType"`
				Content       json.RawMessage `json:"content"`
				InputRequests json.RawMessage `json:"inputRequests"`
				RequestState  string          `json:"requestState"`
			}
			if err := json.Unmarshal(asked[0].Result, &first); err != nil {
				t.Fatal(err)
			}
			if first.ResultType != "input_required" || first.InputRequests == nil || first.RequestState == "" {
				t.Errorf("first response is not input_required as sent: %s", asked[0].Result)
			}
			if string(first.Content) != "[]" {
				t.Errorf("first response content = %s, want []", first.Content)
			}
			if !strings.Contains(string(asked[1].Result), `"resultType": "complete"`) {
				t.Errorf("final response lacks resultType complete: %s", asked[1].Result)
			}
			continue
		}
		// Older protocol: one tools/call, with a server-to-client
		// elicitation/create request and its response inside it.
		if len(calls) != 1 {
			t.Fatalf("tools/call requests = %d, want 1:\n%s", len(calls), raw)
		}
		asked := find(entries, serverToClient, "request", "elicitation/create")
		ans := find(entries, clientToServer, "response", "elicitation/create")
		done := find(entries, serverToClient, "response", "tools/call")
		if len(asked) != 1 || len(ans) != 1 || len(done) != 1 {
			t.Fatalf("elicitation request/response, tools/call response = %d/%d/%d, want 1/1/1:\n%s", len(asked), len(ans), len(done), raw)
		}
		if !(calls[0].Seq < asked[0].Seq && asked[0].Seq < ans[0].Seq && ans[0].Seq < done[0].Seq) {
			t.Errorf("order of entries is wrong:\n%s", raw)
		}
		if !strings.Contains(string(ans[0].Result), `"accept"`) {
			t.Errorf("elicitation answer = %s", ans[0].Result)
		}
	}
}

// TestMessageLogHTTPMatchesWire checks the HTTP logger against the bytes a
// client receives, and that headers (with the bearer token) stay out.
func TestMessageLogHTTPMatchesWire(t *testing.T) {
	fake := newRoutedAlpaca(t, map[string]routeReply{"GET /v2/clock": {200, `{"is_open":true}`}})
	srv, err := NewServer(testConfig(fake.URL), Options{Now: func() time.Time { return fixedNow }, Docs: &fakeDocs{}})
	if err != nil {
		t.Fatal(err)
	}
	logBuf := &lockedBuffer{}
	h := newTestMessageLog(logBuf).Handler(mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{DisableLocalhostProtection: true}))
	ts := httptest.NewServer(h)
	defer ts.Close()

	const token = "Bearer secret-token-123"
	post := func(session, body string) (*http.Response, []string) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", token)
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
			req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var data []string
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				data = append(data, d)
			}
		}
		return resp, data
	}
	resp, _ := post("", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	session := resp.Header.Get("Mcp-Session-Id")
	if session == "" {
		t.Fatal("no session ID")
	}
	post(session, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	_, wire := post(session, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_clock","arguments":{}}}`)
	if len(wire) != 1 {
		t.Fatalf("tools/call stream messages = %d, want 1", len(wire))
	}

	raw := logBuf.String()
	entries := logEntries(t, raw)
	for _, want := range []struct{ dir, kind, method string }{
		{clientToServer, "request", "initialize"},
		{serverToClient, "response", "initialize"},
		{clientToServer, "notification", "notifications/initialized"},
		{clientToServer, "request", "tools/call"},
		{serverToClient, "response", "tools/call"},
	} {
		if got := find(entries, want.dir, want.kind, want.method); len(got) != 1 {
			t.Errorf("%s %s %s entries = %d, want 1:\n%s", want.dir, want.kind, want.method, len(got), raw)
		}
	}
	done := find(entries, serverToClient, "response", "tools/call")
	if len(done) == 1 {
		var sent struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal([]byte(wire[0]), &sent); err != nil {
			t.Fatal(err)
		}
		if compact(t, done[0].Result) != compact(t, sent.Result) {
			t.Errorf("logged result differs from the wire:\nlogged %s\nwire   %s", compact(t, done[0].Result), compact(t, sent.Result))
		}
		if done[0].Session != session || done[0].DurationMS == nil {
			t.Errorf("tools/call response entry = %+v", done[0])
		}
	}
	if strings.Contains(raw, "secret-token") || strings.Contains(raw, "Authorization") {
		t.Error("an HTTP header reached the message log")
	}
}
