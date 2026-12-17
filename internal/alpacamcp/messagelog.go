package alpacamcp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A MessageLog writes every MCP message the server exchanges, in both
// directions, as indented JSON objects one after another (a stream that jq
// reads as is). It is for understanding and debugging client interactions.
//
// It records the JSON-RPC messages as they were on the wire, not as the
// server's handlers saw them: the SDK adds fields after the handlers run,
// such as resultType and _meta.serverInfo for clients on protocol
// 2026-07-28, and those appear here. Use [MessageLog.Transport] for stdio,
// where the SDK's [mcp.LoggingTransport] supplies the encoded messages, and
// [MessageLog.Handler] for the HTTP transports, where request bodies and
// response streams are read as they pass.
//
// With a client on protocol 2026-07-28, a confirmation shows as a tools/call
// whose response has resultType "input_required", inputRequests and
// requestState, then a second tools/call carrying inputResponses. With an
// older client it shows as one tools/call with an elicitation/create request
// and its answer in between. Responses are matched to their requests by ID,
// to show the method and the time taken.
//
// Tool results can contain account data, so treat the log as sensitive.
// Alpaca API keys never pass through MCP messages, and HTTP headers are
// never logged. So sign-in tokens, which travel in the Authorization
// header, never appear in it either; the authorization server's codes and
// tokens never reach this server at all. With sign-in on, the HTTP wrapper
// runs inside the token check, so requests without a valid token are not
// logged. cmd/alpaca-mcp-server's TestSignInOn checks this.
type MessageLog struct {
	mu      sync.Mutex
	w       io.Writer
	now     func() time.Time
	seq     int64
	pending map[pendingKey]pendingRequest
}

const (
	clientToServer = "client → server"
	serverToClient = "server → client"

	// maxLoggedBody is the largest HTTP request body logged. It matches the
	// SDK's default limit, so larger bodies are refused by the SDK anyway.
	maxLoggedBody = 4 << 20
	// maxPending bounds the requests remembered while waiting for responses.
	maxPending = 10000
)

type pendingKey struct {
	session, direction, id string
}

type pendingRequest struct {
	method string
	start  time.Time
}

// messageLogEntry fixes the field order of a log entry.
type messageLogEntry struct {
	Seq        int64           `json:"seq"`
	Time       string          `json:"time"`
	Direction  string          `json:"direction"`
	Kind       string          `json:"kind"` // request, response or notification
	Method     string          `json:"method,omitempty"`
	ID         json.RawMessage `json:"id,omitempty"`
	Session    string          `json:"session,omitempty"`
	DurationMS *float64        `json:"duration_ms,omitempty"`
	Params     json.RawMessage `json:"params,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      json.RawMessage `json:"error,omitempty"`
}

// NewMessageLog returns a log that writes to w.
func NewMessageLog(w io.Writer) *MessageLog {
	return &MessageLog{w: w, now: time.Now, pending: map[pendingKey]pendingRequest{}}
}

// Transport wraps a server transport, such as [mcp.StdioTransport], so that
// every message it reads or writes is logged.
func (l *MessageLog) Transport(t mcp.Transport) mcp.Transport {
	return &mcp.LoggingTransport{Transport: t, Writer: &transportLogWriter{l: l}}
}

// transportLogWriter turns the lines [mcp.LoggingTransport] writes ("read:
// <json>" and "write: <json>", one per message) into log entries.
type transportLogWriter struct {
	l   *MessageLog
	mu  sync.Mutex
	buf []byte
}

func (t *transportLogWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	for {
		i := bytes.IndexByte(t.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		line := string(t.buf[:i])
		t.buf = t.buf[i+1:]
		// The server reads what the client sent and writes what it sends.
		if raw, ok := strings.CutPrefix(line, "read: "); ok {
			t.l.record(clientToServer, "", []byte(raw))
		} else if raw, ok := strings.CutPrefix(line, "write: "); ok {
			t.l.record(serverToClient, "", []byte(raw))
		}
		// Read and write errors (such as EOF when the client exits) are not
		// messages and are left out.
	}
}

// Handler wraps an MCP HTTP handler (streamable HTTP or SSE) so that every
// message in a request body or a response is logged. Only bodies are read;
// headers are not logged.
func (l *MessageLog) Handler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session := r.Header.Get("Mcp-Session-Id")
		if session == "" {
			session = r.URL.Query().Get("sessionid") // the SSE transport
		}
		if r.Method == http.MethodPost && r.Body != nil {
			body, err := io.ReadAll(io.LimitReader(r.Body, maxLoggedBody+1))
			if err == nil && len(body) <= maxLoggedBody {
				l.recordAll(clientToServer, session, body)
			}
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
		}
		lw := &httpLogWriter{ResponseWriter: w, l: l, session: session}
		h.ServeHTTP(lw, r)
		lw.finish()
	})
}

// httpLogWriter logs the messages in a response as they are written: the
// whole body of an application/json response, or each data field of a
// text/event-stream response.
type httpLogWriter struct {
	http.ResponseWriter
	l       *MessageLog
	session string
	mode    string // "json", "sse" or "" (not logged), set on the first write
	started bool
	body    bytes.Buffer // json: the body; sse: the incomplete line
	data    bytes.Buffer // sse: the current event's data
}

func (w *httpLogWriter) WriteHeader(code int) {
	w.start()
	w.ResponseWriter.WriteHeader(code)
}

func (w *httpLogWriter) Write(p []byte) (int, error) {
	w.start()
	n, err := w.ResponseWriter.Write(p)
	switch w.mode {
	case "json":
		w.body.Write(p[:n])
	case "sse":
		w.body.Write(p[:n])
		w.scanSSE()
	}
	return n, err
}

func (w *httpLogWriter) start() {
	if w.started {
		return
	}
	w.started = true
	if w.session == "" {
		w.session = w.Header().Get("Mcp-Session-Id") // set by initialize
	}
	switch ct := w.Header().Get("Content-Type"); {
	case strings.HasPrefix(ct, "application/json"):
		w.mode = "json"
	case strings.HasPrefix(ct, "text/event-stream"):
		w.mode = "sse"
	}
}

// scanSSE consumes complete lines of the event stream.
func (w *httpLogWriter) scanSSE() {
	for {
		b := w.body.Bytes()
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return
		}
		line := strings.TrimSuffix(string(b[:i]), "\r")
		w.body.Next(i + 1)
		if line == "" {
			w.dispatch()
			continue
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			if w.data.Len() > 0 {
				w.data.WriteByte('\n')
			}
			w.data.WriteString(strings.TrimPrefix(data, " "))
		}
	}
}

// dispatch logs the current event's data, if it is a JSON-RPC message. Other
// events, such as the SSE transport's endpoint event, are skipped.
func (w *httpLogWriter) dispatch() {
	data := bytes.TrimSpace(w.data.Bytes())
	if len(data) > 0 && (data[0] == '{' || data[0] == '[') {
		w.l.recordAll(serverToClient, w.session, bytes.Clone(data))
	}
	w.data.Reset()
}

func (w *httpLogWriter) finish() {
	switch w.mode {
	case "json":
		w.l.recordAll(serverToClient, w.session, w.body.Bytes())
	case "sse":
		w.scanSSE()
		w.dispatch()
	}
}

func (w *httpLogWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *httpLogWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// recordAll logs one message or a JSON-RPC batch.
func (l *MessageLog) recordAll(direction, session string, raw []byte) {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '[' {
		var batch []json.RawMessage
		if json.Unmarshal(raw, &batch) == nil {
			for _, m := range batch {
				l.record(direction, session, m)
			}
			return
		}
	}
	l.record(direction, session, raw)
}

// record logs one JSON-RPC message. Bytes that are not one are skipped.
func (l *MessageLog) record(direction, session string, raw []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	if bytes.Equal(m.ID, []byte("null")) {
		m.ID = nil
	}
	e := messageLogEntry{
		Direction: direction, Method: m.Method, ID: m.ID, Session: session,
		Params: m.Params, Result: m.Result, Error: m.Error,
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	switch {
	case m.Method != "" && m.ID != nil:
		e.Kind = "request"
		if len(l.pending) >= maxPending {
			clear(l.pending)
		}
		l.pending[pendingKey{session, direction, string(m.ID)}] = pendingRequest{m.Method, now}
	case m.Method != "":
		e.Kind = "notification"
	default:
		e.Kind = "response"
		// A response travels the other way from its request.
		from := clientToServer
		if direction == clientToServer {
			from = serverToClient
		}
		k := pendingKey{session, from, string(m.ID)}
		p, ok := l.pending[k]
		if !ok && session != "" {
			// The initialize request has no session yet; its response
			// brings the new session ID.
			k.session = ""
			p, ok = l.pending[k]
		}
		if ok {
			delete(l.pending, k)
			e.Method = p.method
			ms := float64(now.Sub(p.start).Microseconds()) / 1000
			e.DurationMS = &ms
		}
	}
	l.seq++
	e.Seq = l.seq
	e.Time = now.UTC().Format("2006-01-02T15:04:05.000Z07:00")

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if enc.Encode(e) != nil {
		return
	}
	_, _ = l.w.Write(buf.Bytes())
}
