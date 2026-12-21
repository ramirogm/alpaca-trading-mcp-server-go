package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/alpacamcp"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/analytics"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/approval"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin/signintest"
)

// syncBuffer collects log output from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeAlpaca answers every Alpaca call and records the ones that write.
type fakeAlpaca struct {
	*httptest.Server
	mu     sync.Mutex
	writes []string
}

func newFakeAlpaca(t *testing.T) *fakeAlpaca {
	f := &fakeAlpaca{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			f.mu.Lock()
			f.writes = append(f.writes, r.Method+" "+r.URL.Path)
			f.mu.Unlock()
			_, _ = io.WriteString(w, `{"id":"o-1","status":"accepted"}`)
			return
		}
		if strings.Contains(r.URL.Path, "FAILME") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such asset"}`)
			return
		}
		_, _ = io.WriteString(w, `{"account_number":"PA-TEST","status":"ACTIVE","cash":"1000"}`)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAlpaca) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

// signedInServer is the HTTP server as run() builds it, with sign-in on
// unless iss is nil.
type signedInServer struct {
	url      string // MCP endpoint
	base     string
	logs     *syncBuffer // slog output (audit lines)
	messages *syncBuffer // --log-messages output
	alpaca   *fakeAlpaca

	closeAnalytics func() // sends the queued events

	approvals *approval.Store // with web approval
	pages     *approval.Web
}

func startServer(t *testing.T, iss *signintest.Issuer, stateless bool) *signedInServer {
	t.Helper()
	return startServerWith(t, iss, stateless, analytics.Config{})
}

// startServerWith is startServer with analytics configured and, when a wait is
// given, with web approval on.
func startServerWith(t *testing.T, iss *signintest.Issuer, stateless bool, ac analytics.Config, approvalWait ...time.Duration) *signedInServer {
	t.Helper()
	s := &signedInServer{logs: &syncBuffer{}, messages: &syncBuffer{}, alpaca: newFakeAlpaca(t)}
	logger := slog.New(slog.NewTextHandler(s.logs, nil))
	// Bind first so the resource URL is known.
	var handler http.Handler
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(hs.Close)
	s.base, s.url = hs.URL, hs.URL+"/mcp"
	opts := alpacamcp.Options{Logger: logger}
	if len(approvalWait) > 0 {
		s.approvals = approval.NewStore(nil)
		opts.WebApproval = &alpacamcp.WebApproval{Store: s.approvals, URL: s.base, Wait: approvalWait[0]}
	}
	server, err := alpacamcp.NewServer(alpacamcp.Config{
		APIKey: "test-key", SecretKey: "test-secret", Paper: true, ConfirmOrders: true,
		TradingBaseURL: s.alpaca.URL, DataBaseURL: s.alpaca.URL,
	}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if s.closeAnalytics, err = analytics.Install(server, ac, "alpaca", "test", logger); err != nil {
		t.Fatal(err)
	}
	s.closeAnalytics = sync.OnceFunc(s.closeAnalytics)
	t.Cleanup(s.closeAnalytics)
	msgLog := alpacamcp.NewMessageLog(s.messages)

	var signIn *signin.Auth
	if iss != nil {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		signIn, err = signin.New(ctx, signin.Config{Issuer: iss.IssuerURL(), Resource: s.url, Logger: logger})
		if err != nil {
			t.Fatal(err)
		}
		server.AddReceivingMiddleware(signin.AuditMiddleware(logger))
	}
	if s.approvals != nil {
		if s.pages, err = approval.NewWeb(approval.Config{Enabled: true, URL: s.base}, s.approvals, signIn, logger); err != nil {
			t.Fatal(err)
		}
	}
	guard := alpacamcp.NewHostOriginGuard("127.0.0.1", nil, nil)
	if stateless {
		// Protocol 2026-07-28, where the confirmation state travels through
		// the client, is served by the SDK only in stateless mode; wire it
		// the same way newHTTPHandler does.
		mux := http.NewServeMux()
		mux.Handle("/mcp", guard.Wrap(signIn.Protect(msgLog.Handler(mcp.NewStreamableHTTPHandler(
			func(*http.Request) *mcp.Server { return server },
			&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true, Stateless: true})))))
		if s.pages != nil {
			s.pages.Routes(mux)
		}
		handler = mux
	} else {
		handler, _ = newHTTPHandler(server, "streamable-http", guard, signIn, msgLog, s.pages)
	}
	return s
}

func bearer(token string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func connectHTTP(t *testing.T, url, token string, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, opts).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: url, HTTPClient: bearer(token)}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestSignInOffNeedsNoToken(t *testing.T) {
	s := startServer(t, nil, false)
	cs := connectHTTP(t, s.url, "", nil)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_account_info", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("get_account_info: %v %+v", err, res)
	}
	resp, err := http.Get(s.base + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("metadata with sign-in off: status %d, want 404", resp.StatusCode)
	}
	if strings.Contains(s.logs.String(), "tool call") {
		t.Errorf("audit line with sign-in off:\n%s", s.logs)
	}
}

func TestSignInOn(t *testing.T) {
	iss := signintest.New(t)
	s := startServer(t, iss, false)

	// No token: the challenge that makes clients start sign-in.
	resp, err := http.Post(s.url, "application/json", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"no-token-client","version":"0"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized ||
		!strings.Contains(resp.Header.Get("WWW-Authenticate"), `resource_metadata="`+s.base+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("no token: status %d, WWW-Authenticate %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}

	resp, err = http.Get(s.base + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatal(err)
	}
	var prm map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&prm)
	resp.Body.Close()
	if prm["resource"] != s.url {
		t.Errorf("metadata = %v", prm)
	}

	// A token for another resource is refused.
	other := iss.Sign(t, iss.Claims("https://other.example/api"))
	if _, err := mcp.NewClient(&mcp.Implementation{Name: "wrong-resource-client", Version: "0"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: s.url, HTTPClient: bearer(other)}, nil); err == nil {
		t.Error("connected with a token for another resource")
	}

	token := iss.Sign(t, iss.Claims(s.url))
	cs := connectHTTP(t, s.url, token, nil)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_account_info", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("get_account_info: %v %+v", err, res)
	}

	logs := s.logs.String()
	want := `msg="tool call" tool=get_account_info user=user-alice email=alice@example.com client=https://claude.ai/oauth/claude-code-client-metadata outcome=ok`
	if !strings.Contains(logs, want) {
		t.Errorf("no audit line %q in:\n%s", want, logs)
	}
	// Neither log ever sees the token or the Authorization header.
	messages := s.messages.String()
	if !strings.Contains(messages, `"get_account_info"`) {
		t.Fatalf("message log is empty or incomplete:\n%s", messages)
	}
	// Requests without a valid token are refused before the message log.
	for _, refused := range []string{"no-token-client", "wrong-resource-client"} {
		if strings.Contains(messages, refused) {
			t.Errorf("message log has the refused request from %s:\n%s", refused, messages)
		}
	}
	for name, out := range map[string]string{"log": logs, "message log": messages} {
		for _, secret := range []string{token, other, "Bearer", "Authorization", "authorization"} {
			if strings.Contains(out, secret) {
				t.Errorf("%s contains %q", name, secret)
			}
		}
	}
}

// The Host/Origin guard answers before the token check.
func TestGuardStaysOutermost(t *testing.T) {
	s := startServer(t, signintest.New(t), false)
	req, _ := http.NewRequest(http.MethodPost, s.url, strings.NewReader("{}"))
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("status %d, want 421", resp.StatusCode)
	}
}

// One person's confirmation cannot authorize another person's call.
func TestConfirmationBoundToSignedInUser(t *testing.T) {
	iss := signintest.New(t)
	s := startServer(t, iss, true)
	aliceToken := iss.Sign(t, iss.Claims(s.url))
	bobClaims := iss.Claims(s.url)
	bobClaims["sub"] = "user-bob"
	bobToken := iss.Sign(t, bobClaims)

	raw := &mcp.ClientOptions{
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return nil, nil // never used: the multi-round-trip loop is off
		},
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	}
	alice := connectHTTP(t, s.url, aliceToken, raw)
	bob := connectHTTP(t, s.url, bobToken, raw)
	order := map[string]any{"symbol": "AAPL", "side": "buy", "qty": "1"}
	accept := mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}
	call := func(cs *mcp.ClientSession, p *mcp.CallToolParams) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	first := call(alice, &mcp.CallToolParams{Name: "place_stock_order", Arguments: order})
	if !first.NeedsInput() || first.RequestState == "" {
		t.Fatalf("first call: want a confirmation request, got %+v", first)
	}
	// Bob replays Alice's state with an approval: he is asked himself.
	if res := call(bob, &mcp.CallToolParams{Name: "place_stock_order", Arguments: order,
		RequestState: first.RequestState, InputResponses: accept}); !res.NeedsInput() {
		t.Fatalf("Bob with Alice's state: want a new prompt, got %+v", res)
	}
	if n := s.alpaca.writeCount(); n != 0 {
		t.Fatalf("orders sent = %d, want 0", n)
	}
	if !strings.Contains(s.logs.String(), "issued to a different user or client") {
		t.Errorf("rejection not logged:\n%s", s.logs)
	}
	// Alice's own approval goes through (to the fake Alpaca API).
	if res := call(alice, &mcp.CallToolParams{Name: "place_stock_order", Arguments: order,
		RequestState: first.RequestState, InputResponses: accept}); res.NeedsInput() || res.IsError {
		t.Fatalf("Alice's approval: got %+v", res)
	}
	if n := s.alpaca.writeCount(); n != 1 {
		t.Fatalf("orders sent = %d, want 1", n)
	}
	if !strings.Contains(s.logs.String(), "tool=place_stock_order user=user-alice") ||
		!strings.Contains(s.logs.String(), "outcome=input_required") {
		t.Errorf("audit lines missing:\n%s", s.logs)
	}
}

// buildBinary builds the server once per test run.
var buildBinary = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "alpaca-mcp-test")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "alpaca-mcp-server")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		return "", &buildError{out}
	}
	return bin, nil
})

type buildError struct{ out []byte }

func (e *buildError) Error() string { return "go build: " + string(e.out) }

// Over stdio, sign-in settings are ignored, even ones HTTP would refuse.
func TestStdioIgnoresSignIn(t *testing.T) {
	bin, err := buildBinary()
	if err != nil {
		t.Fatal(err)
	}
	var stderr syncBuffer
	cmd := exec.Command(bin, "--transport", "stdio")
	cmd.Env = append(os.Environ(),
		"ALPACA_API_KEY=test-key", "ALPACA_SECRET_KEY=test-secret", "ALPACA_PAPER_TRADE=true",
		"TRADING_API_URL="+newFakeAlpaca(t).URL,
		"ALPACA_MCP_AUTH_ISSUER=http://auth.example.com/api/auth",
		"ALPACA_MCP_LOG_MESSAGES=")
	cmd.Stderr = &stderr
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect over stdio: %v\n%s", err, stderr.String())
	}
	defer cs.Close()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_account_info", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("get_account_info over stdio: %v %+v", err, res)
	}
	if !strings.Contains(stderr.String(), "stdio runs without it") {
		t.Errorf("no notice that sign-in is off over stdio:\n%s", stderr.String())
	}
	if strings.Contains(stderr.String(), "tool call") {
		t.Errorf("audit line over stdio:\n%s", stderr.String())
	}
}

// Over HTTP, an http:// public URL or issuer off loopback stops startup.
func TestHTTPRefusesPlainHTTPOffLoopback(t *testing.T) {
	t.Setenv("ALPACA_API_KEY", "test-key")
	t.Setenv("ALPACA_SECRET_KEY", "test-secret")
	t.Setenv("ALPACA_MCP_LOG_MESSAGES", "")
	for _, args := range [][]string{
		{"--auth-issuer", "http://auth.example.com/api/auth"},
		{"--auth-issuer", "http://localhost:3000/api/auth", "--public-url", "http://mcp.example.com/mcp"},
	} {
		err := run(append([]string{"--transport", "streamable-http", "--port", "0"}, args...))
		if err == nil || !strings.Contains(err.Error(), "https") {
			t.Errorf("run(%v) = %v, want an https error", args, err)
		}
	}
}

// Sign-in settings in --env-file take effect like the Alpaca keys do.
func TestEnvFileTurnsOnSignIn(t *testing.T) {
	for _, k := range []string{"ALPACA_API_KEY", "ALPACA_SECRET_KEY", "ALPACA_MCP_AUTH_ISSUER", "ALPACA_MCP_LOG_MESSAGES"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	envFile := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envFile, []byte("ALPACA_API_KEY=test-key\nALPACA_SECRET_KEY=test-secret\n"+
		"ALPACA_MCP_AUTH_ISSUER=http://auth.example.com/api/auth\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The issuer is refused over HTTP, which shows it was read from the file.
	err := run([]string{"--transport", "streamable-http", "--port", "0", "--env-file", envFile})
	if err == nil || !strings.Contains(err.Error(), "auth.example.com") {
		t.Errorf("run = %v, want the issuer from the env file to be checked", err)
	}
}

// A typo in a yes/no setting stops the server, from the environment or from
// --env-file, before anything listens.
func TestTypoInSettingStopsStartup(t *testing.T) {
	for _, k := range []string{"ALPACA_API_KEY", "ALPACA_SECRET_KEY", "ALPACA_PAPER_TRADE", "ALPACA_CONFIRM_ORDERS", "TRADING_API_URL", "ALPACA_MCP_AUTH_ISSUER", "ALPACA_MCP_LOG_MESSAGES"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	for _, tc := range []struct{ name, line, want string }{
		{"paper typo", "ALPACA_PAPER_TRADE=ture", "ALPACA_PAPER_TRADE"},
		{"confirm typo", "ALPACA_CONFIRM_ORDERS=flase", "ALPACA_CONFIRM_ORDERS"},
		{"live URL in paper mode", "TRADING_API_URL=https://api.alpaca.markets", "TRADING_API_URL"},
	} {
		for _, fromFile := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/file=%v", tc.name, fromFile), func(t *testing.T) {
				k, v, _ := strings.Cut(tc.line, "=")
				args := []string{"--transport", "stdio"}
				body := "ALPACA_API_KEY=test-key\nALPACA_SECRET_KEY=test-secret\n"
				if fromFile {
					body += tc.line + "\n"
				} else {
					t.Setenv(k, v)
				}
				envFile := filepath.Join(t.TempDir(), ".env")
				if err := os.WriteFile(envFile, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				err := run(append(args, "--env-file", envFile))
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("run = %v, want an error naming %s", err, tc.want)
				}
				for _, k := range []string{"ALPACA_API_KEY", "ALPACA_SECRET_KEY", k} {
					os.Unsetenv(k)
				}
			})
		}
	}
}
