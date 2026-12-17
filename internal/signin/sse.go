package signin

import (
	"bytes"
	"net/http"
	"sync"
)

// ProtectSSE is Protect for the deprecated SSE transport.
//
// The streamable HTTP handler ties each session to the user that created it
// (TokenInfo.UserID), but the SSE handler does not: anyone with a valid token
// who learns a session ID could post messages into another person's session.
// ProtectSSE adds that binding. When the GET that opens a session writes its
// endpoint event, the session ID in it is recorded with the caller; a POST to
// that session from a different user or client gets 403.
//
// The SSE handler also does not pass TokenInfo to tool handlers. Its session
// runs in the context of the GET, which holds the opener's TokenInfo, so
// CallerFrom finds it there; the binding makes that the poster's identity too.
func (a *Auth) ProtectSSE(h http.Handler) http.Handler {
	s := &sseSessions{owners: map[string]Caller{}}
	return a.Protect(s.wrap(h))
}

type sseSessions struct {
	mu     sync.Mutex
	owners map[string]Caller // session ID -> who opened it
}

func (s *sseSessions) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, _ := CallerFrom(r.Context(), nil)
		switch r.Method {
		case http.MethodPost:
			if id := r.URL.Query().Get("sessionid"); id != "" {
				s.mu.Lock()
				owner, known := s.owners[id]
				s.mu.Unlock()
				if known && (owner.User != caller.User || owner.Client != caller.Client) {
					http.Error(w, "session belongs to another user or client", http.StatusForbidden)
					return
				}
			}
		case http.MethodGet:
			sw := &sniffWriter{ResponseWriter: w, onID: func(id string) {
				s.mu.Lock()
				s.owners[id] = caller
				s.mu.Unlock()
			}}
			defer func() {
				if sw.id != "" {
					s.mu.Lock()
					delete(s.owners, sw.id)
					s.mu.Unlock()
				}
			}()
			w = sw
		}
		h.ServeHTTP(w, r)
	})
}

// sniffWriter finds the session ID in the endpoint event, the first event of
// an SSE stream ("event: endpoint\ndata: /sse?sessionid=ID\n\n"), and passes
// everything through unchanged.
type sniffWriter struct {
	http.ResponseWriter
	buf  []byte
	done bool
	id   string
	onID func(string)
}

var sessionParam = []byte("sessionid=")

func (w *sniffWriter) Write(p []byte) (int, error) {
	if !w.done {
		w.buf = append(w.buf, p...)
		if i := bytes.Index(w.buf, sessionParam); i >= 0 {
			rest := w.buf[i+len(sessionParam):]
			if j := bytes.IndexAny(rest, "&\r\n"); j >= 0 {
				w.id = string(rest[:j])
				w.done = true
				w.buf = nil
				// Recorded before the event reaches the client, so the
				// client cannot post before the binding exists.
				w.onID(w.id)
			}
		}
		if len(w.buf) > 4096 {
			w.done, w.buf = true, nil
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *sniffWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *sniffWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
