package alpacamcp

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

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
	cs := connect(t, testConfig(fake.URL), Options{MessageLog: logBuf})
	call(t, cs, "get_clock", nil)

	raw := logBuf.String()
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

func TestMessageLogShowsConfirmation(t *testing.T) {
	for _, version := range []string{"", "2025-11-25"} {
		fake := newRoutedAlpaca(t, aaplTrade)
		logBuf := &lockedBuffer{}
		el := &elicitRecorder{response: accept()}
		cs := connectWith(t, confirmConfig(fake.URL), Options{MessageLog: logBuf},
			&mcp.ClientOptions{ElicitationHandler: el.handle}, &mcp.ClientSessionOptions{ProtocolVersion: version})
		call(t, cs, "place_stock_order", buy500)

		raw := logBuf.String()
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
			if !strings.Contains(raw, `"inputRequests"`) {
				t.Errorf("no inputRequests logged:\n%s", raw)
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
