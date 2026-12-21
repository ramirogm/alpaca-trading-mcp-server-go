package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/analytics"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin/signintest"
)

// browser is a person's browser: it keeps cookies and follows sign-in.
type browser struct {
	t *testing.T
	c *http.Client
}

func newBrowser(t *testing.T) *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t, &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

func (b *browser) read(resp *http.Response, err error) (int, string) {
	b.t.Helper()
	if err != nil {
		b.t.Error(err)
		return 0, ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (b *browser) open(link string) (int, string) {
	b.t.Helper()
	return b.read(b.c.Get(link))
}

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// decide opens the link, signs in as needed and presses a button.
func (b *browser) decide(link, decision string) (int, string) {
	b.t.Helper()
	status, page := b.open(link)
	m := csrfField.FindStringSubmatch(page)
	if status != http.StatusOK || m == nil {
		b.t.Errorf("approval page: HTTP %d without a form:\n%s", status, page)
		return status, page
	}
	return b.post(link, m[1], decision)
}

func (b *browser) post(link, csrf, decision string) (int, string) {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, link, strings.NewReader(url.Values{"csrf": {csrf}, "decision": {decision}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	u, _ := url.Parse(link)
	req.Header.Set("Origin", u.Scheme+"://"+u.Host)
	return b.read(b.c.Do(req))
}

var buyOne = map[string]any{"symbol": "AAPL", "side": "buy", "qty": "1"}

func tryTool(t *testing.T, cs *mcp.ClientSession, p *mcp.CallToolParams) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	return res, string(raw)
}

func buy(t *testing.T, cs *mcp.ClientSession) (*mcp.CallToolResult, string) {
	t.Helper()
	return tryTool(t, cs, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buyOne})
}

// linkClient declares URL elicitation; open stands for the person following
// the link, and returns the action the client reports.
func linkClient(open func(*mcp.ElicitParams) string) *mcp.ClientOptions {
	return &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{
			Form: &mcp.FormElicitationCapabilities{}, URL: &mcp.URLElicitationCapabilities{}}},
		ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: open(r.Params)}, nil
		},
	}
}

func TestWebApproval(t *testing.T) {
	for _, stateless := range []bool{true, false} { // protocol 2026-07-28 and 2025-11-25
		for _, tc := range []struct {
			name     string
			decision string // pressed on the page; empty when it is never opened
			action   string // reported by the client
			want     string // code in the result; empty when the order is sent
		}{
			{"approved", "approve", "accept", ""},
			{"rejected on the page", "reject", "accept", "declined_by_user"},
			{"client says accept, nobody approved", "", "accept", "approval_pending"},
			{"link declined in the client", "", "decline", "declined_in_client"},
			{"approved, then dismissed in the client", "approve", "cancel", "declined_in_client"},
		} {
			t.Run(fmt.Sprintf("stateless=%v/%s", stateless, tc.name), func(t *testing.T) {
				iss := signintest.New(t)
				s := startServerWith(t, iss, stateless, analytics.Config{}, 50*time.Millisecond)
				var asked []*mcp.ElicitParams
				cs := connectHTTP(t, s.url, iss.Sign(t, iss.Claims(s.url)), linkClient(func(p *mcp.ElicitParams) string {
					asked = append(asked, p)
					if n := s.alpaca.writeCount(); n != 0 {
						t.Errorf("order sent before the decision")
					}
					if tc.decision != "" {
						if status, page := newBrowser(t).decide(p.URL, tc.decision); status != http.StatusOK {
							t.Errorf("deciding: HTTP %d:\n%s", status, page)
						}
					}
					return tc.action
				}))
				res, text := buy(t, cs)
				if len(asked) != 1 {
					t.Fatalf("asked %d times, want once", len(asked))
				}
				p := asked[0]
				if p.Mode != "url" || !strings.HasPrefix(p.URL, s.base+"/approvals/") || !strings.Contains(p.Message, "[PAPER] Buy 1 AAPL") {
					t.Errorf("request = %+v", p)
				}
				if strings.Contains(p.URL, "AAPL") {
					t.Errorf("the link carries order details: %s", p.URL)
				}
				if (p.ElicitationID == "") != stateless {
					t.Errorf("elicitationId = %q with stateless=%v", p.ElicitationID, stateless)
				}
				sent := s.alpaca.writeCount()
				if tc.want == "" {
					if res.IsError || sent != 1 {
						t.Fatalf("approved order: sent %d, result %s", sent, text)
					}
					return
				}
				if !res.IsError || sent != 0 || !strings.Contains(text, `"code":"`+tc.want+`"`) {
					t.Fatalf("want %s and nothing sent; sent %d, result %s", tc.want, sent, text)
				}
			})
		}
	}
}

// Protocol 2025-11-25: a client may keep its prompt open until the server says
// the person is done, as OpenCode does. Either decision must end the wait.
func TestWebApprovalTellsTheClientWhenDecided(t *testing.T) {
	for decision, orders := range map[string]int{"approve": 1, "reject": 0} {
		t.Run(decision, func(t *testing.T) {
			iss := signintest.New(t)
			s := startServerWith(t, iss, false, analytics.Config{}, 10*time.Millisecond)
			done := make(chan string, 1)
			opts := linkClient(func(p *mcp.ElicitParams) string {
				select {
				case id := <-done:
					t.Errorf("told the client %q is done before the decision", id)
				case <-time.After(100 * time.Millisecond):
				}
				newBrowser(t).decide(p.URL, decision)
				select {
				case id := <-done:
					if id != p.ElicitationID {
						t.Errorf("completed %q, want %q", id, p.ElicitationID)
					}
				case <-time.After(5 * time.Second):
					t.Error("the client was never told about the decision")
				}
				return "accept"
			})
			opts.ElicitationCompleteHandler = func(_ context.Context, r *mcp.ElicitationCompleteNotificationRequest) {
				done <- r.Params.ElicitationID
			}
			cs := connectHTTP(t, s.url, iss.Sign(t, iss.Claims(s.url)), opts)
			if res, text := buy(t, cs); res.IsError != (orders == 0) || s.alpaca.writeCount() != orders {
				t.Fatalf("sent %d, want %d; result %s", s.alpaca.writeCount(), orders, text)
			}
		})
	}
}

// A person often says "done" in the client before pressing Approve.
func TestWebApprovalWaitsForTheDecision(t *testing.T) {
	iss := signintest.New(t)
	s := startServerWith(t, iss, true, analytics.Config{}, 10*time.Second)
	cs := connectHTTP(t, s.url, iss.Sign(t, iss.Claims(s.url)), linkClient(func(p *mcp.ElicitParams) string {
		go func() {
			time.Sleep(100 * time.Millisecond)
			newBrowser(t).decide(p.URL, "approve")
		}()
		return "accept"
	}))
	if res, text := buy(t, cs); res.IsError || s.alpaca.writeCount() != 1 {
		t.Fatalf("sent %d, result %s", s.alpaca.writeCount(), text)
	}
}

// Clients that cannot open links get the page's address, and an approval given
// there lets the repeated call through, once.
func TestWebApprovalWithoutLinkSupport(t *testing.T) {
	for name, opts := range map[string]*mcp.ClientOptions{
		"no elicitation": nil,
		"forms only": {ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			t.Error("the client was shown a form")
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			iss := signintest.New(t)
			s := startServerWith(t, iss, true, analytics.Config{}, 10*time.Millisecond)
			cs := connectHTTP(t, s.url, iss.Sign(t, iss.Claims(s.url)), opts)
			needsApproval := func(what string) {
				t.Helper()
				if res, text := buy(t, cs); !res.IsError || !strings.Contains(text, "approval_required") || !strings.Contains(text, s.base+"/approvals") {
					t.Fatalf("%s: want approval_required, got %s", what, text)
				}
			}
			needsApproval("first call")
			needsApproval("repeated call")

			b := newBrowser(t)
			_, page := b.open(s.base + "/approvals")
			links := regexp.MustCompile(`href="(/approvals/[\w-]{22})"`).FindAllStringSubmatch(page, -1)
			if len(links) != 1 {
				t.Fatalf("%d requests on the page, want 1:\n%s", len(links), page)
			}
			b.decide(s.base+links[0][1], "approve")

			// The approval is for 1 share, not 500.
			res, text := tryTool(t, cs, &mcp.CallToolParams{Name: "place_stock_order",
				Arguments: map[string]any{"symbol": "AAPL", "side": "buy", "qty": "500"}})
			if !res.IsError || s.alpaca.writeCount() != 0 {
				t.Fatalf("another order went through: %s", text)
			}
			if res, text := buy(t, cs); res.IsError || s.alpaca.writeCount() != 1 {
				t.Fatalf("approved call: sent %d, result %s", s.alpaca.writeCount(), text)
			}
			needsApproval("after the approval was used")
			if _, page := b.open(s.base + links[0][1]); !strings.Contains(page, "has used this approval") {
				t.Errorf("page after use:\n%s", page)
			}
		})
	}
}

// A wrong call is refused before an approval request is opened: nobody is
// asked to approve it, and nothing is sent.
func TestWebApprovalRefusesInvalidCallsFirst(t *testing.T) {
	iss := signintest.New(t)
	s := startServerWith(t, iss, true, analytics.Config{}, 10*time.Millisecond)
	cs := connectHTTP(t, s.url, iss.Sign(t, iss.Claims(s.url)), linkClient(func(*mcp.ElicitParams) string {
		t.Error("the person was asked to approve an invalid call")
		return "decline"
	}))
	res, text := tryTool(t, cs, &mcp.CallToolParams{Name: "close_position",
		Arguments: map[string]any{"symbol_or_asset_id": "AAPL", "quantity": 1}})
	if !res.IsError || !strings.Contains(text, `"code":"invalid_arguments"`) || !strings.Contains(text, `"field":"quantity"`) {
		t.Fatalf("want invalid_arguments for quantity, got %s", text)
	}
	if n := s.alpaca.writeCount(); n != 0 {
		t.Fatalf("sent %d writes", n)
	}
	if _, page := newBrowser(t).open(s.base + "/approvals"); regexp.MustCompile(`href="/approvals/[\w-]{22}"`).MatchString(page) {
		t.Fatalf("an approval request was opened:\n%s", page)
	}
}

// Nothing a client sends counts as approval, and neither does another person.
func TestWebApprovalCannotBeForged(t *testing.T) {
	iss := signintest.New(t)
	s := startServerWith(t, iss, true, analytics.Config{}, 10*time.Millisecond)
	opts := linkClient(func(*mcp.ElicitParams) string { return "accept" })
	opts.MultiRoundTrip = &mcp.MultiRoundTripOptions{Disabled: true}
	alice := connectHTTP(t, s.url, iss.Sign(t, iss.Claims(s.url)), opts)
	bobClaims := iss.Claims(s.url)
	bobClaims["sub"] = "user-bob"
	bob := connectHTTP(t, s.url, iss.Sign(t, bobClaims), opts)
	otherClaims := iss.Claims(s.url)
	otherClaims["client_id"] = "https://other.example/client"
	other := connectHTTP(t, s.url, iss.Sign(t, otherClaims), opts)

	accept := mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}
	first, _ := buy(t, alice)
	if !first.NeedsInput() {
		t.Fatalf("first call: %+v", first)
	}
	link := first.InputRequests["confirm"].(*mcp.ElicitParams).URL

	// Bob has Alice's link. He sees nothing of her order and cannot decide it.
	iss.SignInAs("user-bob", "bob@example.com")
	bb := newBrowser(t)
	status, page := bb.open(link)
	if status != http.StatusNotFound || strings.Contains(page, "AAPL") {
		t.Errorf("Bob opens Alice's link: HTTP %d:\n%s", status, page)
	}
	if strings.Contains(page, "alice") {
		t.Errorf("the page tells Bob about Alice:\n%s", page)
	}
	bobAsk, _ := tryTool(t, bob, &mcp.CallToolParams{Name: "place_stock_order", Arguments: map[string]any{"symbol": "MSFT", "side": "buy", "qty": "1"}})
	_, page = bb.open(bobAsk.InputRequests["confirm"].(*mcp.ElicitParams).URL)
	csrf := csrfField.FindStringSubmatch(page)[1]
	if status, _ := bb.post(link, csrf, "approve"); status != http.StatusNotFound {
		t.Errorf("Bob approves Alice's request: HTTP %d, want 404", status)
	}

	iss.SignInAs("user-alice", "alice@example.com")
	newBrowser(t).decide(link, "approve")
	for name, tc := range map[string]struct {
		cs    *mcp.ClientSession
		state string
	}{
		"Bob with Alice's state":            {bob, first.RequestState},
		"Alice's other client, same state":  {other, first.RequestState},
		"Alice's other client, no state":    {other, ""},
		"Bob with a made-up state":          {bob, "AAAAAAAAAAAAAAAAAAAAAA"},
		"Bob with no state, just an answer": {bob, ""},
	} {
		if res, text := tryTool(t, tc.cs, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buyOne,
			RequestState: tc.state, InputResponses: accept}); !res.NeedsInput() {
			t.Errorf("%s: want to be asked, got %s", name, text)
		}
	}
	if n := s.alpaca.writeCount(); n != 0 {
		t.Fatalf("orders sent = %d, want 0", n)
	}
	// Alice's approval is still there for Alice's call, once.
	retry := &mcp.CallToolParams{Name: "place_stock_order", Arguments: buyOne, RequestState: first.RequestState, InputResponses: accept}
	if res, text := tryTool(t, alice, retry); res.IsError || s.alpaca.writeCount() != 1 {
		t.Fatalf("Alice's approved call: %s", text)
	}
	if res, text := tryTool(t, alice, retry); !res.IsError || s.alpaca.writeCount() != 1 || !strings.Contains(text, "approval_used") {
		t.Fatalf("replayed approval: %s", text)
	}
	logs := s.logs.String()
	if !strings.Contains(logs, `msg="decision on the approval page" decision=approved tool=place_stock_order`) {
		t.Errorf("decision not logged:\n%s", logs)
	}
}

func TestWebApprovalRefusesUnsafeSettings(t *testing.T) {
	t.Setenv("ALPACA_API_KEY", "test-key")
	t.Setenv("ALPACA_SECRET_KEY", "test-secret")
	t.Setenv("ALPACA_MCP_LOG_MESSAGES", "")
	t.Setenv("ALPACA_MCP_AUTH_ISSUER", "")
	http := []string{"--transport", "streamable-http", "--port", "0"}
	signedIn := append(http[:len(http):len(http)], "--auth-issuer", "http://localhost:3000/api/auth")
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"stdio", nil, []string{"--transport", "stdio"}, "stdio"},
		{"no sign-in", nil, http, "needs sign-in"},
		{"confirmation off", map[string]string{"ALPACA_CONFIRM_ORDERS": "false"}, signedIn, "contradict"},
		{"typo", map[string]string{"ALPACA_MCP_WEB_APPROVAL": "ture"}, http, "want true or false"},
		{"http off this machine", map[string]string{"ALPACA_MCP_APPROVAL_URL": "http://mcp.example.com"}, signedIn, "https"},
		{"certificate without key", map[string]string{"ALPACA_MCP_APPROVAL_URL": "https://localhost:8443", "ALPACA_MCP_APPROVAL_TLS_CERT": "c.pem"}, signedIn, "both"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALPACA_MCP_WEB_APPROVAL", "true")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if err := run(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("run = %v, want an error with %q", err, tc.want)
			}
		})
	}
}

// With a certificate, the pages are served over https on their own port.
func TestWebApprovalOverHTTPS(t *testing.T) {
	bin, err := buildBinary()
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	dir := t.TempDir()
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	_ = os.WriteFile(certFile, certPEM, 0o600)
	_ = os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600)

	freePort := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		_, p, _ := net.SplitHostPort(l.Addr().String())
		return p
	}
	mcpPort, tlsPort := freePort(), freePort()
	origin := "https://localhost:" + tlsPort
	iss := signintest.New(t)
	var stderr syncBuffer
	cmd := exec.Command(bin, "--transport", "streamable-http", "--port", mcpPort, "--auth-issuer", iss.IssuerURL())
	cmd.Env = append(os.Environ(), "ALPACA_API_KEY=test-key", "ALPACA_SECRET_KEY=test-secret", "ALPACA_MCP_LOG_MESSAGES=",
		"ALPACA_MCP_WEB_APPROVAL=true", "ALPACA_MCP_APPROVAL_URL="+origin,
		"ALPACA_MCP_APPROVAL_TLS_CERT="+certFile, "ALPACA_MCP_APPROVAL_TLS_KEY="+keyFile)
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Signal(os.Interrupt); _ = cmd.Wait() })

	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certPEM)
	b := newBrowser(t)
	b.c.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	var resp *http.Response
	for range 100 {
		if resp, err = b.c.Get(origin + "/approvals"); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	status, page := b.read(resp, err)
	if status != http.StatusOK || !strings.Contains(page, "Signed in as alice@example.com") {
		t.Fatalf("HTTP %d:\n%s\n%s", status, page, stderr.String())
	}
	u, _ := url.Parse(origin)
	if c := b.c.Jar.Cookies(u); len(c) != 1 || !strings.HasPrefix(c[0].Name, "__Host-") {
		t.Errorf("cookies = %v, want one __Host- cookie", c)
	}
	// They are not on the plain http port as well.
	if resp, err := http.Get("http://localhost:" + mcpPort + "/approvals"); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("approval page on the MCP port: %v %v", resp, err)
	}
}
