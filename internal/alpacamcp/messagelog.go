package alpacamcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The message log writes every MCP message the server handles, in both
// directions, as indented JSON objects one after another (a stream that jq
// reads as is). It is for understanding and debugging client interactions and
// is off unless Options.MessageLog is set.
//
// It records MCP methods with their params and results as the SDK sees them,
// not raw JSON-RPC bytes, so it works the same over stdio, streamable HTTP and
// SSE. Each request is logged when it arrives and again when its response is
// ready, so a server-to-client request made in the middle of a tool call
// appears between them. With a client on protocol 2026-07-28, a confirmation
// shows as a tools/call whose result carries inputRequests and requestState,
// then a second tools/call carrying inputResponses. With an older client it
// shows as one tools/call with an elicitation/create request and its answer
// inside it. Results are logged as the tool returned them: the resultType
// field the SDK adds on the wire for 2026-07-28 clients is not shown.
//
// Tool results can contain account data, so treat the log as sensitive.
// Alpaca API keys never pass through MCP messages and so never appear in it.

const (
	clientToServer = "client → server"
	serverToClient = "server → client"
)

type messageLog struct {
	mu  sync.Mutex
	w   io.Writer
	now func() time.Time
	seq atomic.Int64
}

// messageLogEntry fixes the field order of a log entry.
type messageLogEntry struct {
	Seq        int64           `json:"seq"`
	Time       string          `json:"time"`
	Direction  string          `json:"direction"`
	Kind       string          `json:"kind"` // request, response or notification
	Method     string          `json:"method"`
	ID         any             `json:"id,omitempty"`
	Session    string          `json:"session,omitempty"`
	DurationMS *float64        `json:"duration_ms,omitempty"`
	Params     json.RawMessage `json:"params,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
}

func installMessageLog(s *mcp.Server, w io.Writer, now func() time.Time) {
	l := &messageLog{w: w, now: now}
	s.AddReceivingMiddleware(l.middleware(clientToServer, serverToClient))
	s.AddSendingMiddleware(l.middleware(serverToClient, clientToServer))
}

func (l *messageLog) middleware(in, out string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			var id any
			if rid := req.GetID(); rid.IsValid() {
				id = rid.Raw()
			}
			session := ""
			if s := req.GetSession(); s != nil {
				session = s.ID()
			}
			kind := "request"
			if strings.HasPrefix(method, "notifications/") {
				kind = "notification"
			}
			l.write(messageLogEntry{
				Direction: in, Kind: kind, Method: method, ID: id, Session: session,
				Params: rawJSON(req.GetParams()),
			})
			start := l.now()
			res, err := next(ctx, method, req)
			if kind == "notification" {
				return res, err
			}
			ms := float64(l.now().Sub(start).Microseconds()) / 1000
			e := messageLogEntry{
				Direction: out, Kind: "response", Method: method, ID: id, Session: session,
				DurationMS: &ms, Result: rawJSON(res),
			}
			if err != nil {
				e.Error = err.Error()
			}
			l.write(e)
			return res, err
		}
	}
}

func (l *messageLog) write(e messageLogEntry) {
	e.Seq = l.seq.Add(1)
	e.Time = l.now().UTC().Format("2006-01-02T15:04:05.000Z07:00")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(e); err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.w.Write(buf.Bytes())
}

// rawJSON encodes v for the log, or returns nil for a nil value.
func rawJSON(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(map[string]string{"log_error": "could not encode: " + err.Error()})
	}
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	return b
}
