package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/alpacamcp"
)

// startHTTP serves the MCP server over streamable HTTP on a loopback port.
func startHTTP(t *testing.T, stateless bool) (*http.Server, *mcp.Server, *listenStreams, string) {
	t.Helper()
	server, err := alpacamcp.NewServer(alpacamcp.Config{
		APIKey: "test-key", SecretKey: "test-secret", Paper: true,
		TradingBaseURL: "http://127.0.0.1:1", DataBaseURL: "http://127.0.0.1:1",
	}, alpacamcp.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	listens := newListenStreams()
	server.AddReceivingMiddleware(listens.middleware)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true, Stateless: stateless}))
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = httpServer.Serve(ln) }()
	t.Cleanup(func() { _ = httpServer.Close() })
	return httpServer, server, listens, "http://" + ln.Addr().String() + "/mcp"
}

// listenBody is a protocol 2026-07-28 subscriptions/listen request.
const listenBody = `{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen","params":{` +
	`"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
	`"io.modelcontextprotocol/clientCapabilities":{},` +
	`"io.modelcontextprotocol/clientInfo":{"name":"shutdown-test","version":"0"}},` +
	`"notifications":{"toolsListChanged":true}}}`

// openListen opens a listen stream and waits for its acknowledgment. It
// returns a channel that receives every later SSE data line, and is closed
// when the stream ends.
func openListen(t *testing.T, url string) <-chan string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(listenBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "subscriptions/listen")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("listen: HTTP %d: %s", resp.StatusCode, b)
	}
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
				lines <- strings.TrimSpace(data)
			}
		}
	}()
	select {
	case first := <-lines:
		if !strings.Contains(first, "notifications/subscriptions/acknowledged") {
			t.Fatalf("first message = %s, want the acknowledgment", first)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no acknowledgment on the listen stream")
	}
	return lines
}

// post sends one JSON-RPC message and returns the response.
func post(t *testing.T, url, sessionID, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// openLegacyStream starts a 2025-11-25 session and opens its standalone GET
// event stream, the long-lived connection older clients keep. The returned
// channel is closed when the stream ends.
func openLegacyStream(t *testing.T, url string) <-chan struct{} {
	t.Helper()
	resp := post(t, url, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{`+
		`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"shutdown-test","version":"0"}}}`)
	sessionID := resp.Header.Get("Mcp-Session-Id")
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if sessionID == "" {
		t.Fatalf("initialize: HTTP %d and no session ID", resp.StatusCode)
	}
	resp = post(t, url, sessionID, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	resp.Body.Close()

	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Mcp-Session-Id", sessionID)
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("GET stream: HTTP %d", stream.StatusCode)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer stream.Body.Close()
		_, _ = io.Copy(io.Discard, stream.Body)
	}()
	select {
	case <-ended:
		t.Fatal("GET stream ended right away")
	case <-time.After(200 * time.Millisecond):
	}
	return ended
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// TestShutdownClosesLegacySessions covers today's HTTP mode (stateful, so
// clients speak 2025-11-25).
func TestShutdownClosesLegacySessions(t *testing.T) {
	httpServer, server, listens, url := startHTTP(t, false)
	ended := openLegacyStream(t, url)

	start := time.Now()
	if err := shutdown(httpServer, server, listens, 10*time.Second, quietLogger()); err != nil {
		t.Errorf("shutdown: %v", err)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the GET stream is still open after shutdown")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("shutdown took %v; it should not wait for the timeout", d)
	}
}

// TestShutdownEndsListenStreamsCleanly covers protocol 2026-07-28, which the
// SDK serves over HTTP only in stateless mode.
func TestShutdownEndsListenStreamsCleanly(t *testing.T) {
	httpServer, server, listens, url := startHTTP(t, true)
	lines := openListen(t, url)

	start := time.Now()
	errc := make(chan error, 1)
	go func() {
		errc <- shutdown(httpServer, server, listens, 10*time.Second, quietLogger())
	}()

	var gotResult bool
	for line := range lines {
		if strings.Contains(line, `"id":1`) && strings.Contains(line, `"result"`) {
			gotResult = true
		}
	}
	if !gotResult {
		t.Error("the listen stream ended without its subscriptions/listen result")
	}
	select {
	case err := <-errc:
		if err != nil {
			t.Errorf("shutdown: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown did not return")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("shutdown took %v; it should not wait for the timeout", d)
	}
	if _, err := http.Post(url, "application/json", strings.NewReader("{}")); err == nil {
		t.Error("server still accepts connections after shutdown")
	}
}

// TestPlainShutdownWaitsForListenStreams documents why shutdown closes MCP
// sessions: http.Server.Shutdown alone never sees a listen stream go idle.
func TestPlainShutdownWaitsForOpenStreams(t *testing.T) {
	for name, open := range map[string]func(t *testing.T) *http.Server{
		"2025-11-25 GET stream": func(t *testing.T) *http.Server {
			httpServer, _, _, url := startHTTP(t, false)
			openLegacyStream(t, url)
			return httpServer
		},
		"2026-07-28 listen stream": func(t *testing.T) *http.Server {
			httpServer, _, _, url := startHTTP(t, true)
			openListen(t, url)
			return httpServer
		},
	} {
		t.Run(name, func(t *testing.T) {
			httpServer := open(t)
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			if err := httpServer.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("plain Shutdown = %v, want it to time out on the open stream", err)
			}
		})
	}
}
