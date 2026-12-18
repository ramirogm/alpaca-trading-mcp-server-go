// Command alpaca-mcp-server runs the Alpaca MCP server over stdio,
// streamable HTTP or SSE.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/alpacamcp"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func defaultPort() int {
	if p, err := strconv.Atoi(os.Getenv("PORT")); err == nil && p > 0 {
		return p
	}
	return 8000
}

func run(args []string) error {
	// Older Docker/Helm configs ran `alpaca-mcp-server serve ...`.
	if len(args) > 0 && args[0] == "serve" {
		args = args[1:]
	}

	fs := flag.NewFlagSet("alpaca-mcp-server", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Alpaca MCP Server — Trading API integration for Model Context Protocol.\n\n"+
			"Usage: alpaca-mcp-server [flags]\n\nFlags:\n")
		fs.PrintDefaults()
		fmt.Fprintf(fs.Output(), "\nToolsets for ALPACA_TOOLSETS: %v\n", alpacamcp.ToolsetNames())
	}
	transport := fs.String("transport", "stdio", "transport protocol: stdio, streamable-http or sse")
	host := fs.String("host", "127.0.0.1", "host to bind (HTTP transports only)")
	port := fs.Int("port", defaultPort(), "port to bind (HTTP transports only; defaults to $PORT or 8000)")
	envFile := fs.String("env-file", "", "load environment variables from this file before starting")
	allowedHosts := fs.String("allowed-hosts", os.Getenv("ALPACA_MCP_ALLOWED_HOSTS"),
		"comma-separated Host header values accepted over HTTP (default: loopback and --host; \"*\" allows any)")
	allowedOrigins := fs.String("allowed-origins", os.Getenv("ALPACA_MCP_ALLOWED_ORIGINS"),
		"comma-separated browser Origins accepted over HTTP (default: origins on allowed hosts; \"*\" allows any)")
	logMessages := fs.String("log-messages", os.Getenv("ALPACA_MCP_LOG_MESSAGES"),
		"log every MCP message as indented JSON to this file (\"-\" for stderr); off when empty")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		fmt.Printf("alpaca-mcp-server %s (mirrors upstream %s)\n", alpacamcp.Version, alpacamcp.UpstreamVersion)
		return nil
	}
	switch *transport {
	case "stdio", "streamable-http", "sse":
	default:
		return fmt.Errorf("invalid --transport %q (want stdio, streamable-http or sse)", *transport)
	}

	if *envFile != "" {
		if err := alpacamcp.LoadEnvFile(*envFile); err != nil {
			return fmt.Errorf("loading --env-file: %w", err)
		}
	}

	// Logs go to stderr: stdout carries the stdio protocol.
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	cfg := alpacamcp.ConfigFromEnv()
	if cfg.APIKey == "" || cfg.SecretKey == "" {
		return errors.New("ALPACA_API_KEY and ALPACA_SECRET_KEY must be set.\n" +
			"Set them in your MCP client config's env block or pass --env-file.")
	}
	if !cfg.Paper {
		logger.Warn("LIVE trading is enabled (ALPACA_PAPER_TRADE=false): orders use real money")
	}

	opts := alpacamcp.Options{Logger: logger}
	var msgLog *alpacamcp.MessageLog
	if *logMessages != "" {
		w, closeLog, err := openMessageLog(*logMessages)
		if err != nil {
			return fmt.Errorf("opening --log-messages: %w", err)
		}
		defer closeLog()
		msgLog = alpacamcp.NewMessageLog(w)
		logger.Info("logging every MCP message as JSON (may include account data)", "to", *logMessages)
	}

	server, err := alpacamcp.NewServer(cfg, opts)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *transport == "stdio" {
		var t mcp.Transport = &mcp.StdioTransport{}
		if msgLog != nil {
			t = msgLog.Transport(t)
		}
		return server.Run(ctx, t)
	}

	listens := newListenStreams()
	server.AddReceivingMiddleware(listens.middleware)
	getServer := func(*http.Request) *mcp.Server { return server }
	guard := alpacamcp.NewHostOriginGuard(*host,
		alpacamcp.SplitCSV(*allowedHosts), alpacamcp.SplitCSV(*allowedOrigins))

	mux := http.NewServeMux()
	var path string
	var handler http.Handler
	if *transport == "streamable-http" {
		path = "/mcp"
		// The guard replaces the SDK's own localhost check, which would
		// otherwise reject allowed non-loopback hosts behind a local proxy.
		handler = mcp.NewStreamableHTTPHandler(getServer,
			&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true})
	} else {
		path = "/sse"
		handler = mcp.NewSSEHandler(getServer, &mcp.SSEOptions{DisableLocalhostProtection: true})
	}
	if msgLog != nil {
		// Inside the guard, so refused requests are not logged.
		handler = msgLog.Handler(handler)
	}
	mux.Handle(path, guard.Wrap(handler))

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	if *allowedHosts == "" && (*host == "0.0.0.0" || *host == "::") {
		logger.Warn("bound to all interfaces but only loopback Host headers are accepted; set --allowed-hosts")
	}
	httpServer := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		logger.Info("serving MCP", "transport", *transport, "url", "http://"+addr+path)
		errCh <- httpServer.ListenAndServe()
	}()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logger.Info("shutting down", "timeout", shutdownTimeout)
		return shutdown(httpServer, server, listens, shutdownTimeout, logger)
	}
}

// shutdownTimeout bounds a graceful shutdown. It stays under the 30 seconds
// that ECS and Kubernetes wait between SIGTERM and SIGKILL by default.
const shutdownTimeout = 20 * time.Second

// shutdown stops an HTTP transport gracefully.
//
// http.Server.Shutdown alone is not enough: it waits for connections to go
// idle, and a long-lived stream never does, so the process would exit with
// those streams cut. The streams are:
//
//   - subscriptions/listen (protocol 2026-07-28, stateless HTTP). Each is
//     ended through listens, so its handler returns and the client gets the
//     subscriptions/listen result: a clean end, after which it reconnects
//     elsewhere. Its one-request session then closes by itself.
//   - the standalone GET stream of a stateful session (protocol 2025-11-25
//     and earlier, and the SSE transport). Those sessions are closed.
//
// Shutdown runs throughout: it stops new connections at once and returns
// when every request has finished, including tool calls already running.
// Whatever is still open at the timeout is closed by force.
func shutdown(httpServer *http.Server, server *mcp.Server, listens *listenStreams, timeout time.Duration, logger *slog.Logger) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- httpServer.Shutdown(ctx) }()

	if n := listens.endAll(); n > 0 {
		logger.Info("ended subscriptions/listen streams", "count", n)
	}

	// Closing a stateless session here instead would race with its listen
	// handler: the SDK marks the session closed before the result is
	// written, and the result is dropped. Stateless sessions have no ID.
	var stateful []*mcp.ServerSession
	for ss := range server.Sessions() {
		if ss.ID() != "" {
			stateful = append(stateful, ss)
		}
	}
	for _, ss := range stateful {
		go func() {
			if err := ss.Close(); err != nil {
				logger.Debug("closing MCP session", "id", ss.ID(), "error", err)
			}
		}()
	}
	if len(stateful) > 0 {
		logger.Info("closed MCP sessions", "count", len(stateful))
	}

	err := <-done
	if errors.Is(err, context.DeadlineExceeded) {
		logger.Warn("graceful shutdown timed out; closing remaining connections", "timeout", timeout)
		return httpServer.Close()
	}
	return err
}

// listenStreams lets shutdown end open subscriptions/listen requests. The
// SDK's listen handler waits until its context is done and then returns the
// subscriptions/listen result, so the middleware gives each listen a context
// that endAll can cancel.
type listenStreams struct {
	mu      sync.Mutex
	next    int
	cancels map[int]context.CancelFunc
	ending  bool
}

func newListenStreams() *listenStreams {
	return &listenStreams{cancels: map[int]context.CancelFunc{}}
}

func (l *listenStreams) middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != "subscriptions/listen" {
			return next(ctx, method, req)
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		l.mu.Lock()
		if l.ending {
			// A listen that arrives during shutdown is acknowledged and
			// ended at once.
			cancel()
		}
		id := l.next
		l.next++
		l.cancels[id] = cancel
		l.mu.Unlock()
		defer func() {
			l.mu.Lock()
			delete(l.cancels, id)
			l.mu.Unlock()
		}()
		return next(ctx, method, req)
	}
}

// endAll ends every open listen stream, and any opened from now on, and
// returns how many were open.
func (l *listenStreams) endAll() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ending = true
	for _, cancel := range l.cancels {
		cancel()
	}
	return len(l.cancels)
}

// openMessageLog opens the --log-messages destination: "-" or "stderr" for
// standard error (never stdout, which carries the stdio protocol), otherwise a
// file appended to and readable only by its owner.
func openMessageLog(dest string) (io.Writer, func(), error) {
	if dest == "-" || dest == "stderr" {
		return os.Stderr, func() {}, nil
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, err
	}
	return f, func() { _ = f.Close() }, nil
}
