package signin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin/signintest"
)

const testResource = "http://127.0.0.1:8000/mcp"

// protected serves a handler that records the TokenInfo it sees.
func protected(t *testing.T, a *Auth) (http.Handler, func() *auth.TokenInfo) {
	t.Helper()
	var seen *auth.TokenInfo
	h := a.Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = auth.TokenInfoFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	return h, func() *auth.TokenInfo { return seen }
}

func do(h http.Handler, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, testResource, strings.NewReader("{}"))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestValidTokenPasses(t *testing.T) {
	iss := signintest.New(t)
	h, seen := protected(t, newTestAuth(t, iss, testResource, nil))
	rec := do(h, iss.Sign(t, iss.Claims(testResource)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	ti := seen()
	if ti == nil || ti.UserID != "user-alice" {
		t.Fatalf("TokenInfo = %+v, want sub user-alice", ti)
	}
	if ti.Extra[ClientIDKey] != "https://claude.ai/oauth/claude-code-client-metadata" || ti.Extra[EmailKey] != "alice@example.com" {
		t.Errorf("Extra = %v", ti.Extra)
	}
	if ti.Expiration.IsZero() {
		t.Error("no expiration")
	}

	// azp alone identifies the client too, and a trailing slash on aud is
	// insignificant.
	c := iss.Claims(testResource + "/")
	delete(c, "client_id")
	if rec := do(h, iss.Sign(t, c)); rec.Code != http.StatusOK {
		t.Errorf("azp only: status %d: %s", rec.Code, rec.Body)
	}
}

func TestNoTokenGetsChallenge(t *testing.T) {
	iss := signintest.New(t)
	a := newTestAuth(t, iss, testResource, nil)
	h, _ := protected(t, a)
	rec := do(h, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
	got := rec.Header().Get("WWW-Authenticate")
	want := `Bearer resource_metadata="http://127.0.0.1:8000/.well-known/oauth-protected-resource/mcp", scope="alpaca"`
	if got != want {
		t.Errorf("WWW-Authenticate = %q, want %q", got, want)
	}
}

func TestBadTokensRejected(t *testing.T) {
	iss := signintest.New(t)
	var logs lockedBuffer
	h, _ := protected(t, newTestAuth(t, iss, testResource, &logs))

	edit := func(f func(jwt.MapClaims)) string {
		c := iss.Claims(testResource)
		f(c)
		return iss.Sign(t, c)
	}
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)

	cases := map[string]string{
		"token for another service (aud)": edit(func(c jwt.MapClaims) { c["aud"] = "https://other.example/api" }),
		"wrong issuer":                    edit(func(c jwt.MapClaims) { c["iss"] = "https://evil.example/api/auth" }),
		"issuer with trailing slash":      edit(func(c jwt.MapClaims) { c["iss"] = iss.IssuerURL() + "/" }),
		"expired":                         edit(func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Minute).Unix() }),
		"no exp":                          edit(func(c jwt.MapClaims) { delete(c, "exp") }),
		"not yet valid":                   edit(func(c jwt.MapClaims) { c["nbf"] = time.Now().Add(time.Hour).Unix() }),
		"no sub":                          edit(func(c jwt.MapClaims) { delete(c, "sub") }),
		"no client": edit(func(c jwt.MapClaims) {
			delete(c, "azp")
			delete(c, "client_id")
		}),
		"missing typ": func() string {
			tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, iss.Claims(testResource))
			tok.Header["kid"] = iss.KID
			delete(tok.Header, "typ")
			s, _ := tok.SignedString(iss.Priv)
			return s
		}(),
		"typ JWT (an ID token)": func() string {
			tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, iss.Claims(testResource))
			tok.Header["kid"] = iss.KID
			s, _ := tok.SignedString(iss.Priv) // typ defaults to JWT
			return s
		}(),
		"alg none": func() string {
			tok := jwt.NewWithClaims(jwt.SigningMethodNone, iss.Claims(testResource))
			tok.Header["typ"] = "at+jwt"
			tok.Header["kid"] = iss.KID
			s, _ := tok.SignedString(jwt.UnsafeAllowNoneSignatureType)
			return s
		}(),
		"HS256 with the public key as secret": func() string {
			tok := jwt.NewWithClaims(jwt.SigningMethodHS256, iss.Claims(testResource))
			tok.Header["typ"] = "at+jwt"
			tok.Header["kid"] = iss.KID
			s, _ := tok.SignedString([]byte(iss.Pub))
			return s
		}(),
		"unknown kid": func() string {
			tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, iss.Claims(testResource))
			tok.Header["typ"] = "at+jwt"
			tok.Header["kid"] = "someone-elses-key"
			s, _ := tok.SignedString(otherPriv)
			return s
		}(),
		"right kid, wrong key": func() string {
			tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, iss.Claims(testResource))
			tok.Header["typ"] = "at+jwt"
			tok.Header["kid"] = iss.KID
			s, _ := tok.SignedString(otherPriv)
			return s
		}(),
		"garbage": "not-a-jwt",
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			rec := do(h, token)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401 (%s)", rec.Code, rec.Body)
			}
			got := rec.Header().Get("WWW-Authenticate")
			want := `Bearer error="invalid_token", resource_metadata="http://127.0.0.1:8000/.well-known/oauth-protected-resource/mcp"`
			if !strings.HasPrefix(got, want) {
				t.Errorf("WWW-Authenticate = %q, want prefix %q", got, want)
			}
			if strings.Contains(logs.String(), token) {
				t.Error("the token was logged")
			}
		})
	}
	if !strings.Contains(logs.String(), `msg="rejected access token" path=/mcp reason=`) {
		t.Errorf("rejections not logged with path and reason:\n%s", logs.String())
	}
}

// A token without the alpaca scope gets 403 insufficient_scope (RFC 6750
// §3.1), which tells the client to ask for that scope.
func TestMissingScopeIsInsufficientScope(t *testing.T) {
	iss := signintest.New(t)
	h, _ := protected(t, newTestAuth(t, iss, testResource, nil))
	c := iss.Claims(testResource)
	c["scope"] = "openid email"
	rec := do(h, iss.Sign(t, c))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", rec.Code)
	}
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, `error="insufficient_scope"`) ||
		!strings.Contains(got, `resource_metadata="http://127.0.0.1:8000/.well-known/oauth-protected-resource/mcp"`) ||
		!strings.Contains(got, `scope="alpaca"`) {
		t.Errorf("WWW-Authenticate = %q", got)
	}
}

func TestResourceMetadata(t *testing.T) {
	iss := signintest.New(t)
	a := newTestAuth(t, iss, testResource, nil)
	mux := http.NewServeMux()
	a.Routes(mux, "/mcp", nil)
	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8000"+path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"resource":                 testResource,
			"authorization_servers":    []any{iss.IssuerURL()},
			"scopes_supported":         []any{"alpaca", "offline_access"},
			"bearer_methods_supported": []any{"header"},
			"resource_name":            "Alpaca MCP Server",
		}
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("%s:\n got %s\nwant %s", path, gotJSON, wantJSON)
		}
	}
}

func TestConfigChecks(t *testing.T) {
	ctx := context.Background()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		issuer, resource string
		ok               bool
	}{
		{"http://localhost:3000/api/auth", "http://localhost:8000/mcp", true},
		{"http://127.0.0.1:3000/api/auth", "http://[::1]:8000/mcp", true},
		{"https://auth.example.com/api/auth", "https://mcp.example.com/mcp", true},
		{"http://localhost:3000/api/auth", "http://mcp.example.com/mcp", false},    // http off loopback
		{"http://auth.example.com/api/auth", "https://mcp.example.com/mcp", false}, // http issuer off loopback
		{"http://192.168.1.10:3000/api/auth", "http://localhost:8000/mcp", false},
		{"localhost:3000", "http://localhost:8000/mcp", false},
		{"http://localhost:3000/api/auth", "", false},
	} {
		_, err := New(ctx, Config{Issuer: tc.issuer, Resource: tc.resource, Logger: quiet})
		if (err == nil) != tc.ok {
			t.Errorf("New(%q, %q) error = %v, want ok=%v", tc.issuer, tc.resource, err, tc.ok)
		}
	}
	if got, _ := ResourceMetadataURL("https://example.com/alpaca/mcp/"); got != "https://example.com/.well-known/oauth-protected-resource/alpaca/mcp" {
		t.Errorf("ResourceMetadataURL = %q", got)
	}
}

// bearerClient is an HTTP client that sends token on every request.
func bearerClient(token string) *http.Client {
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+token)
		return http.DefaultTransport.RoundTrip(r)
	})}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// echoServer is an MCP server with one tool that reports who called it.
func echoServer(logger *slog.Logger) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "echo", Version: "0"}, nil)
	type in struct {
		Secret string `json:"secret"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "whoami"}, func(ctx context.Context, req *mcp.CallToolRequest, _ in) (*mcp.CallToolResult, any, error) {
		c, _ := CallerFrom(ctx, req.Extra)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: c.User + " " + c.Client}}}, nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "fails"}, func(context.Context, *mcp.CallToolRequest, in) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "no"}}}, nil, nil
	})
	s.AddReceivingMiddleware(AuditMiddleware(logger))
	return s
}

func connectClient(t *testing.T, transport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callText(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestAuditLineOverStreamableHTTP(t *testing.T) {
	iss := signintest.New(t)
	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	a := newTestAuth(t, iss, srv.URL+"/mcp", &logs)
	server := echoServer(logger)
	mux.Handle("/mcp", a.Protect(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)))

	token := iss.Sign(t, iss.Claims(srv.URL+"/mcp"))
	cs := connectClient(t, &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: bearerClient(token)})
	text, _ := callText(t, cs, "whoami", map[string]any{"secret": "argument-value-42"})
	if text != "user-alice https://claude.ai/oauth/claude-code-client-metadata" {
		t.Errorf("tool saw caller %q", text)
	}
	if _, isErr := callText(t, cs, "fails", map[string]any{"secret": "x"}); !isErr {
		t.Error("fails did not fail")
	}

	out := logs.String()
	for _, want := range []string{
		`msg="tool call" tool=whoami user=user-alice email=alice@example.com client=https://claude.ai/oauth/claude-code-client-metadata outcome=ok duration_ms=`,
		`msg="tool call" tool=fails user=user-alice email=alice@example.com client=https://claude.ai/oauth/claude-code-client-metadata outcome=tool_error`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{token, "argument-value-42", "Bearer"} {
		if strings.Contains(out, secret) {
			t.Errorf("log contains %q:\n%s", secret, out)
		}
	}
}

func TestSSESessionsBoundToCaller(t *testing.T) {
	iss := signintest.New(t)
	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	resource := srv.URL + "/sse"
	a := newTestAuth(t, iss, resource, &logs)
	server := echoServer(logger)
	mux.Handle("/sse", a.ProtectSSE(mcp.NewSSEHandler(func(*http.Request) *mcp.Server { return server }, nil)))

	alice := iss.Sign(t, iss.Claims(resource))
	bobClaims := iss.Claims(resource)
	bobClaims["sub"] = "user-bob"
	bob := iss.Sign(t, bobClaims)

	// The tool sees the caller although the SSE handler passes no TokenInfo.
	cs := connectClient(t, &mcp.SSEClientTransport{Endpoint: resource, HTTPClient: bearerClient(alice)})
	if text, _ := callText(t, cs, "whoami", map[string]any{"secret": "x"}); text != "user-alice https://claude.ai/oauth/claude-code-client-metadata" {
		t.Errorf("tool saw caller %q", text)
	}
	if !strings.Contains(logs.String(), `tool=whoami user=user-alice`) {
		t.Errorf("no audit line for the SSE call:\n%s", logs.String())
	}

	// Open a raw stream as Alice to learn her session ID, then post to it as
	// Bob.
	req, _ := http.NewRequest(http.MethodGet, resource, nil)
	req.Header.Set("Authorization", "Bearer "+alice)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 512)
	n, _ := resp.Body.Read(buf)
	_, after, ok := strings.Cut(string(buf[:n]), "data: ")
	if !ok {
		t.Fatalf("no endpoint event in %q", buf[:n])
	}
	endpoint := srv.URL + strings.TrimSpace(after)

	post := func(token string) int {
		r, _ := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"x","version":"0"}}}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := post(bob); code != http.StatusForbidden {
		t.Errorf("Bob posting into Alice's session: status %d, want 403", code)
	}
	if code := post(alice); code != http.StatusAccepted {
		t.Errorf("Alice posting into her session: status %d, want 202", code)
	}
}
