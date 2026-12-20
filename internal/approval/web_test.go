package approval

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin/signintest"
)

type site struct {
	*httptest.Server
	iss   *signintest.Issuer
	store *Store
}

func newSite(t *testing.T) *site {
	t.Helper()
	s := &site{iss: signintest.New(t), store: NewStore(nil)}
	mux := http.NewServeMux()
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	auth, err := signin.New(ctx, signin.Config{Issuer: s.iss.IssuerURL(), Resource: s.URL + "/mcp", Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Config{Enabled: true}.Resolve(s.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	web, err := NewWeb(cfg, s.store, auth, logger)
	if err != nil {
		t.Fatal(err)
	}
	web.Routes(mux)
	return s
}

func client() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

func send(t *testing.T, c *http.Client, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func get(t *testing.T, c *http.Client, u string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	return send(t, c, req)
}

func (s *site) request(t *testing.T, args map[string]any, summary string) string {
	t.Helper()
	k := aliceKey
	k.User, k.Client = "user-alice", "https://claude.ai/oauth/claude-code-client-metadata"
	r, err := s.store.Open(Request{Key: k, Args: args, Summary: summary})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func TestPageShowsTheRequestSafely(t *testing.T) {
	s := newSite(t)
	id := s.request(t, map[string]any{"symbol": "AA<b>PL\u202e", "legs": []any{"x\u200b"}}, "Buy <script>alert(1)</script>")
	resp, page := get(t, client(), s.URL+"/approvals/"+id)
	for _, want := range []string{"LIVE ACCOUNT", "claude.ai", "Signed in as alice@example.com", "&lt;script&gt;", `AA&lt;b&gt;PL\u202e`, `\u{200b}`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "<script") {
		t.Error("the page has a script")
	}
	h := resp.Header
	if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") ||
		h.Get("Cache-Control") != "no-store" || h.Get("X-Frame-Options") != "DENY" {
		t.Errorf("headers = %v", h)
	}
}

func TestPostsAreProtected(t *testing.T) {
	s := newSite(t)
	id := s.request(t, nil, "Buy 1 AAPL")
	link := s.URL + "/approvals/" + id
	c := client()
	_, page := get(t, c, link)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page)[1]

	for _, tc := range []struct {
		name, origin, host, csrf, decision string
		client                             *http.Client
		want                               int
	}{
		{"another origin", "http://localhost:3000", "", csrf, "approve", c, http.StatusForbidden},
		{"null origin", "null", "", csrf, "approve", c, http.StatusForbidden},
		{"no origin", "", "", csrf, "approve", c, http.StatusForbidden},
		{"another host", "http://evil.example", "evil.example", csrf, "approve", c, http.StatusMisdirectedRequest},
		{"no token", s.URL, "", "", "approve", c, http.StatusForbidden},
		{"wrong token", s.URL, "", "x", "approve", c, http.StatusForbidden},
		{"no decision", s.URL, "", csrf, "", c, http.StatusBadRequest},
		{"not signed in", s.URL, "", csrf, "approve", client(), http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, link, strings.NewReader(url.Values{"csrf": {tc.csrf}, "decision": {tc.decision}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			req.Host = tc.host
			if resp, _ := send(t, tc.client, req); resp.StatusCode != tc.want {
				t.Errorf("HTTP %d, want %d", resp.StatusCode, tc.want)
			}
			if q, _ := s.store.Get(id, "user-alice"); q.Status != Pending {
				t.Fatalf("status %s, want pending", q.Status)
			}
		})
	}
	// Opening the link never decides anything, whatever its query says.
	get(t, c, link+"?decision=approve&csrf="+csrf)
	if q, _ := s.store.Get(id, "user-alice"); q.Status != Pending {
		t.Fatalf("a GET decided the request: %s", q.Status)
	}
}

func TestSignInChecks(t *testing.T) {
	for name, edit := range map[string]func(jwt.MapClaims){
		"another client's token": func(c jwt.MapClaims) { c["aud"] = "https://claude.ai/oauth/claude-code-client-metadata" },
		"several audiences":      func(c jwt.MapClaims) { c["aud"] = []string{ClientID, "other"} },
		"wrong nonce":            func(c jwt.MapClaims) { c["nonce"] = "replayed" },
		"no nonce":               func(c jwt.MapClaims) { delete(c, "nonce") },
		"another issuer":         func(c jwt.MapClaims) { c["iss"] = "https://evil.example" },
		"expired":                func(c jwt.MapClaims) { c["exp"] = 1000 },
		"nobody":                 func(c jwt.MapClaims) { delete(c, "sub") },
	} {
		t.Run(name, func(t *testing.T) {
			s := newSite(t)
			s.iss.EditIDToken = edit
			if resp, page := get(t, client(), s.URL+"/approvals"); resp.StatusCode != http.StatusBadRequest || strings.Contains(page, "Signed in as") {
				t.Errorf("HTTP %d:\n%s", resp.StatusCode, page)
			}
		})
	}

	// A sign-in finished in another browser signs nobody in there (login CSRF).
	s := newSite(t)
	mine := client()
	mine.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
		if r.URL.Path == callbackURL {
			return http.ErrUseLastResponse
		}
		return nil
	}
	resp, _ := get(t, mine, s.URL+"/approvals")
	callback := resp.Header.Get("Location")
	if !strings.Contains(callback, callbackURL) {
		t.Fatalf("no callback: %q", callback)
	}
	if resp, _ := get(t, client(), callback); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("foreign callback: HTTP %d, want 400", resp.StatusCode)
	}
	// After signing in, next only leads back to these pages.
	c := client()
	resp, _ = get(t, c, s.URL+"/approvals/sign-in?next="+url.QueryEscape("//evil.example/approvals/"))
	if got := resp.Request.URL.String(); got != s.URL+"/approvals" {
		t.Errorf("ended at %s", got)
	}
}

func TestResolve(t *testing.T) {
	for _, tc := range []struct {
		in       Config
		resource string
		want     string // empty: an error
	}{
		{Config{}, "http://localhost:8000/mcp", "http://localhost:8000"},
		{Config{}, "https://MCP.example.com:443/mcp", "https://mcp.example.com"},
		{Config{URL: "https://localhost:8443/"}, "http://localhost:8000/mcp", "https://localhost:8443"},
		{Config{URL: "http://mcp.example.com"}, "http://localhost:8000/mcp", ""},
		{Config{URL: "https://mcp.example.com/base"}, "http://localhost:8000/mcp", ""},
		{Config{URL: "localhost:8443"}, "http://localhost:8000/mcp", ""},
		{Config{URL: "http://localhost:8443", CertFile: "c", KeyFile: "k"}, "http://localhost:8000/mcp", ""},
	} {
		got, err := tc.in.Resolve(tc.resource)
		if (err != nil) != (tc.want == "") || (err == nil && got.URL != tc.want) {
			t.Errorf("%+v: %q, %v; want %q", tc.in, got.URL, err, tc.want)
		}
	}
}
