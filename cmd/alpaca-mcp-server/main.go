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
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/alpacamcp"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/analytics"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/approval"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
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
	authIssuer := fs.String("auth-issuer", os.Getenv("ALPACA_MCP_AUTH_ISSUER"),
		"turn on OAuth sign-in (HTTP transports only): the authorization server's issuer, e.g. http://localhost:3000/api/auth")
	publicURL := fs.String("public-url", os.Getenv("ALPACA_MCP_PUBLIC_URL"),
		"with sign-in, this server's public MCP URL, the audience of its tokens (default http://localhost:<port>/mcp, or /sse)")
	authJWKS := fs.String("auth-jwks-url", os.Getenv("ALPACA_MCP_AUTH_JWKS_URL"),
		"with sign-in, where the issuer publishes its signing keys (default <issuer>/jwks)")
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
		// Flag defaults were read from the environment before the file was
		// loaded. Read them again, so that, say, ALPACA_MCP_AUTH_ISSUER in
		// the file turns sign-in on. Flags given on the command line win.
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		for name, env := range envFlags {
			if v, ok := os.LookupEnv(env); ok && !set[name] {
				if err := fs.Set(name, v); err != nil {
					return fmt.Errorf("%s from --env-file: %w", env, err)
				}
			}
		}
	}

	// Logs go to stderr: stdout carries the stdio protocol.
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	cfg, err := alpacamcp.ConfigFromEnv()
	if err != nil {
		return err
	}
	if cfg.APIKey == "" || cfg.SecretKey == "" {
		return errors.New("ALPACA_API_KEY and ALPACA_SECRET_KEY must be set.\n" +
			"Set them in your MCP client config's env block or pass --env-file.")
	}
	if !cfg.Paper {
		logger.Warn("LIVE trading is enabled (ALPACA_PAPER_TRADE=false): orders use real money")
		if !cfg.ConfirmOrders {
			logger.Warn("LIVE trading with ALPACA_CONFIRM_ORDERS=false: orders, closes and exercises run without asking anyone")
		}
	}
	if cfg.TradingEndpoint() == alpacamcp.EndpointCustom {
		mode := "paper"
		if !cfg.Paper {
			mode = "live"
		}
		u, _ := url.Parse(cfg.TradingURL())
		logger.Info("custom trading endpoint: prompts and pages label the account from ALPACA_PAPER_TRADE",
			"host", u.Host, "label", mode)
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

	resource := *publicURL
	if resource == "" {
		path := "/mcp"
		if *transport == "sse" {
			path = "/sse"
		}
		resource = "http://localhost:" + strconv.Itoa(*port) + path
	}

	approvalCfg, err := approval.ConfigFromEnv()
	if err != nil {
		return err
	}
	var approvals *approval.Store
	if approvalCfg.Enabled {
		// Never start without the protection that was asked for.
		switch {
		case *transport == "stdio":
			return errors.New("ALPACA_MCP_WEB_APPROVAL needs an HTTP transport with sign-in; over stdio, turn it off")
		case *authIssuer == "":
			return errors.New("ALPACA_MCP_WEB_APPROVAL needs sign-in (--auth-issuer), to know whose approval counts")
		case !cfg.ConfirmOrders:
			return errors.New("ALPACA_MCP_WEB_APPROVAL and ALPACA_CONFIRM_ORDERS=false contradict each other")
		}
		if approvalCfg, err = approvalCfg.Resolve(resource); err != nil {
			return err
		}
		approvals = approval.NewStore(nil)
		defer approvals.Close()
		opts.WebApproval = &alpacamcp.WebApproval{Store: approvals, URL: approvalCfg.URL}
	}

	server, err := alpacamcp.NewServer(cfg, opts)
	if err != nil {
		return err
	}

	analyticsCfg, err := analytics.ConfigFromEnv()
	if err != nil {
		return err
	}
	closeAnalytics, err := analytics.Install(server, analyticsCfg, alpacamcp.ServerName, alpacamcp.Version, logger)
	if err != nil {
		return fmt.Errorf("analytics: %w", err)
	}
	defer closeAnalytics() // after the transports have shut down
	if analyticsCfg.Token != "" {
		logger.Info("sending tool-call analytics to PostHog", "arguments_and_results", analyticsCfg.Payloads)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *transport == "stdio" {
		if *authIssuer != "" {
			logger.Info("sign-in applies to the HTTP transports only; stdio runs without it", "auth_issuer", *authIssuer)
		}
		var t mcp.Transport = &mcp.StdioTransport{}
		if msgLog != nil {
			t = msgLog.Transport(t)
		}
		return server.Run(ctx, t)
	}

	listens := newListenStreams()
	server.AddReceivingMiddleware(listens.middleware)
	guard := alpacamcp.NewHostOriginGuard(*host,
		alpacamcp.SplitCSV(*allowedHosts), alpacamcp.SplitCSV(*allowedOrigins))

	var signIn *signin.Auth
	if *authIssuer != "" {
		signIn, err = signin.New(ctx, signin.Config{
			Issuer: *authIssuer, Resource: resource, JWKSURL: *authJWKS, Logger: logger,
		})
		if err != nil {
			return fmt.Errorf("sign-in: %w", err)
		}
		server.AddReceivingMiddleware(signin.AuditMiddleware(logger))
		logger.Info("sign-in on", "issuer", *authIssuer, "resource", resource,
			"resource_metadata", signIn.ResourceMetadataURL())
		go signIn.CheckAuthServer(ctx)
	} else if *publicURL != "" || *authJWKS != "" {
		logger.Warn("--public-url and --auth-jwks-url have no effect without --auth-issuer")
	}

	var pages *approval.Web
	if approvals != nil {
		if pages, err = approval.NewWeb(approvalCfg, approvals, signIn, logger); err != nil {
			return err
		}
		logger.Info("orders need approval on the web page", "url", approvalCfg.URL+"/approvals")
		if strings.HasPrefix(approvalCfg.URL, "http://") {
			logger.Warn("the approval page is on http: some clients, such as Codex, refuse to open http links; set ALPACA_MCP_APPROVAL_URL to an https address")
		}
	}
	sharedPages := pages
	if approvalCfg.CertFile != "" {
		sharedPages = nil // on their own port, below
	}

	handler, path := newHTTPHandler(server, *transport, guard, signIn, msgLog, sharedPages)
	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	if *allowedHosts == "" && (*host == "0.0.0.0" || *host == "::") {
		logger.Warn("bound to all interfaces but only loopback Host headers are accepted; set --allowed-hosts")
	}
	httpServer := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 2)
	if pages != nil && sharedPages == nil {
		mux := http.NewServeMux()
		pages.Routes(mux)
		tlsServer := &http.Server{Addr: net.JoinHostPort(*host, approvalCfg.Port()), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		defer tlsServer.Close() // nothing on these pages takes long
		go func() {
			errCh <- fmt.Errorf("approval pages: %w", tlsServer.ListenAndServeTLS(approvalCfg.CertFile, approvalCfg.KeyFile))
		}()
	}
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
		if approvals != nil {
			approvals.Close() // calls waiting for a decision answer now
		}
		return shutdown(httpServer, server, listens, shutdownTimeout, logger)
	}
}

// envFlags maps the flags whose default comes from an environment variable to
// that variable.
var envFlags = map[string]string{
	"allowed-hosts":   "ALPACA_MCP_ALLOWED_HOSTS",
	"allowed-origins": "ALPACA_MCP_ALLOWED_ORIGINS",
	"log-messages":    "ALPACA_MCP_LOG_MESSAGES",
	"auth-issuer":     "ALPACA_MCP_AUTH_ISSUER",
	"public-url":      "ALPACA_MCP_PUBLIC_URL",
	"auth-jwks-url":   "ALPACA_MCP_AUTH_JWKS_URL",
}

// newHTTPHandler serves the MCP endpoint for transport ("streamable-http" or
// "sse") behind the Host/Origin guard and, when signIn is not nil, the
// bearer-token check. With sign-in it also serves the protected-resource
// metadata, and the approval pages when pages is not nil. It returns the
// handler and the MCP endpoint's path.
func newHTTPHandler(server *mcp.Server, transport string, guard *alpacamcp.HostOriginGuard, signIn *signin.Auth, msgLog *alpacamcp.MessageLog, pages *approval.Web) (http.Handler, string) {
	getServer := func(*http.Request) *mcp.Server { return server }
	mux := http.NewServeMux()
	var path string
	var h http.Handler
	if transport == "streamable-http" {
		path = "/mcp"
		// The guard replaces the SDK's own localhost check, which would
		// otherwise reject allowed non-loopback hosts behind a local proxy.
		h = mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{DisableLocalhostProtection: true})
	} else {
		path = "/sse"
		h = mcp.NewSSEHandler(getServer, &mcp.SSEOptions{DisableLocalhostProtection: true})
	}
	// The message log sits inside the guard and the token check, so
	// refused requests, and requests without a valid token, are not logged.
	if msgLog != nil {
		h = msgLog.Handler(h)
	}
	if signIn != nil {
		if transport == "streamable-http" {
			h = signIn.Protect(h)
		} else {
			h = signIn.ProtectSSE(h)
		}
	}
	// The guard stays outermost, so a request from a disallowed host or
	// origin is refused before its token is looked at.
	mux.Handle(path, guard.Wrap(h))
	if signIn != nil {
		signIn.Routes(mux, path, guard.Wrap)
	}
	if pages != nil {
		pages.Routes(mux) // with their own, stricter host and origin checks
	}
	return mux, path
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
