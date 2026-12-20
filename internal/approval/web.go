package approval

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// ClientID is the OAuth client of these pages at the authorization server
// (authserver/src/approval-client.ts).
const ClientID = "alpaca-mcp-approvals"

const (
	sessionTTL  = time.Hour
	signInTTL   = 10 * time.Minute
	callbackURL = "/approvals/callback"
)

// Web serves the approval pages. People sign in at the same authorization
// server as MCP clients do, with the authorization code flow and PKCE, and see
// and decide only their own requests.
type Web struct {
	origin string // scheme://host[:port]
	store  *Store
	auth   *signin.Auth
	client *http.Client
	logger *slog.Logger
	key    []byte // signs the sign-in cookie

	mu       sync.Mutex
	sessions map[string]*session
}

// session is one signed-in browser.
type session struct {
	caller signin.Caller
	csrf   string
	exp    time.Time
}

// NewWeb returns the pages for cfg, which must have been resolved.
func NewWeb(cfg Config, store *Store, auth *signin.Auth, logger *slog.Logger) (*Web, error) {
	key, err := randomText()
	if err != nil {
		return nil, err
	}
	return &Web{
		origin: cfg.URL, store: store, auth: auth, logger: logger, key: []byte(key),
		client: &http.Client{
			Timeout: 10 * time.Second,
			// The token endpoint has no reason to redirect, and following
			// one would carry the code elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sessions: map[string]*session{},
	}, nil
}

// Routes adds the pages to mux.
func (w *Web) Routes(mux *http.ServeMux) {
	mux.Handle("GET /approvals", w.guard(w.list))
	mux.Handle("GET /approvals/{id}", w.guard(w.show))
	mux.Handle("POST /approvals/{id}", w.guard(w.decide))
	mux.Handle("GET /approvals/sign-in", w.guard(w.signIn))
	mux.Handle("GET "+callbackURL, w.guard(w.callback))
}

// guard refuses requests for another host (DNS rebinding) and posts from
// another origin, and sets the security headers.
func (w *Web) guard(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		hd := rw.Header()
		hd.Set("Content-Security-Policy", contentSecurityPolicy)
		// same-origin, not no-referrer: with no-referrer browsers send
		// "Origin: null" when the form is posted.
		hd.Set("Referrer-Policy", "same-origin")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Cache-Control", "no-store")
		scheme, _, _ := strings.Cut(w.origin, "://")
		if u, err := url.Parse(scheme + "://" + r.Host); err != nil || canonicalOrigin(u) != w.origin {
			w.message(rw, http.StatusMisdirectedRequest, "Wrong address", "Open this page at "+w.origin+"/approvals.", "")
			return
		}
		if r.Method == http.MethodPost && r.Header.Get("Origin") != w.origin {
			w.message(rw, http.StatusForbidden, "Not allowed", "This request did not come from the approval page.", "")
			return
		}
		h(rw, r)
	})
}

func (w *Web) list(rw http.ResponseWriter, r *http.Request) {
	s := w.session(r)
	if s == nil {
		w.startSignIn(rw, r, "/approvals", false)
		return
	}
	v := pageView{Title: "Waiting for your approval", Email: s.name()}
	for _, q := range w.store.List(s.caller.User) {
		v.List = append(v.List, w.viewOf(q))
	}
	w.render(rw, http.StatusOK, "list", v)
}

func (w *Web) show(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s := w.session(r)
	if s == nil {
		w.startSignIn(rw, r, "/approvals/"+url.PathEscape(id), false)
		return
	}
	q, err := w.store.Get(id, s.caller.User)
	if err != nil {
		w.notFound(rw, s, id)
		return
	}
	if q.Status == Pending && q.Refresh != nil {
		// The person decides on current prices, not those of the call.
		q.Summary = q.Refresh(r.Context())
	}
	w.showRequest(rw, http.StatusOK, s, q)
}

func (w *Web) decide(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s := w.session(r)
	if s == nil {
		// Not a redirect: the page's form-action policy makes browsers
		// block a posted form that ends at the sign-in server.
		w.render(rw, http.StatusUnauthorized, "message", pageView{Title: "You were signed out",
			Text: "Nothing was decided.", Again: "/approvals/" + url.PathEscape(id)})
		return
	}
	r.Body = http.MaxBytesReader(rw, r.Body, 4096)
	if subtle.ConstantTimeCompare([]byte(r.PostFormValue("csrf")), []byte(s.csrf)) != 1 {
		w.message(rw, http.StatusForbidden, "Please try again", "The page was out of date. Nothing was decided.", s.name())
		return
	}
	var approve bool
	switch r.PostFormValue("decision") {
	case "approve":
		approve = true
	case "reject":
	default:
		w.message(rw, http.StatusBadRequest, "Please try again", "Choose Approve or Reject.", s.name())
		return
	}
	q, err := w.store.Decide(id, s.caller.User, approve)
	switch {
	case errors.Is(err, ErrNotFound):
		w.notFound(rw, s, id)
		return
	case errors.Is(err, ErrDecided):
		w.showRequest(rw, http.StatusConflict, s, q)
		return
	}
	w.logger.Info("decision on the approval page", "decision", q.Status, "tool", q.Tool, "approval", q.ID,
		"user", s.caller.User, "email", s.caller.Email, "client", q.Client)
	http.Redirect(rw, r, "/approvals/"+q.ID, http.StatusSeeOther)
}

func (w *Web) notFound(rw http.ResponseWriter, s *session, id string) {
	v := pageView{Title: "Nothing to approve here", Email: s.name(), Next: "/approvals/" + url.PathEscape(id),
		Text: "This request doesn't exist, is too old, or belongs to another account."}
	w.render(rw, http.StatusNotFound, "message", v)
}

// --- sign-in ---

// signInState travels in a signed cookie while the person is at the
// authorization server, so it can only be finished in the browser that began.
type signInState struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Next     string `json:"next"`
	Exp      int64  `json:"exp"`
}

// signIn starts over with the sign-in form, to use another account.
func (w *Web) signIn(rw http.ResponseWriter, r *http.Request) {
	w.startSignIn(rw, r, r.URL.Query().Get("next"), true)
}

func (w *Web) startSignIn(rw http.ResponseWriter, r *http.Request, next string, otherAccount bool) {
	if next != "/approvals" && !strings.HasPrefix(next, "/approvals/") {
		next = "/approvals"
	}
	fail := func(err error) {
		w.logger.Warn("approval page: cannot start sign-in", "error", err)
		w.message(rw, http.StatusBadGateway, "Sign-in is not available", "The sign-in server can't be reached. Nothing was decided. Try again shortly.", "")
	}
	meta, err := w.metadata(r.Context())
	if err != nil {
		fail(err)
		return
	}
	st := signInState{Next: next, Exp: time.Now().Add(signInTTL).Unix()}
	for _, p := range []*string{&st.State, &st.Nonce, &st.Verifier} {
		if *p, err = randomText(); err != nil {
			fail(err)
			return
		}
	}
	u, err := url.Parse(meta.AuthorizationEndpoint)
	if err != nil {
		fail(err)
		return
	}
	challenge := sha256.Sum256([]byte(st.Verifier))
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", ClientID)
	q.Set("redirect_uri", w.origin+callbackURL)
	q.Set("scope", "openid email")
	q.Set("state", st.State)
	q.Set("nonce", st.Nonce)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
	q.Set("code_challenge_method", "S256")
	if otherAccount {
		q.Set("prompt", "login")
	}
	u.RawQuery = q.Encode()
	http.SetCookie(rw, w.cookie(signInCookie(st.State), w.seal(st), callbackURL, signInTTL))
	http.Redirect(rw, r, u.String(), http.StatusFound)
}

func (w *Web) callback(rw http.ResponseWriter, r *http.Request) {
	fail := func(reason string) {
		w.logger.Info("approval page: sign-in failed", "reason", reason)
		w.message(rw, http.StatusBadRequest, "Sign-in did not finish", "Nothing was decided. Open the approval link again.", "")
	}
	q := r.URL.Query()
	name := signInCookie(q.Get("state"))
	c, err := r.Cookie(name)
	if err != nil {
		fail("no sign-in in progress in this browser")
		return
	}
	http.SetCookie(rw, w.cookie(name, "", callbackURL, -1)) // single use
	st, ok := w.unseal(c.Value)
	if !ok || subtle.ConstantTimeCompare([]byte(st.State), []byte(q.Get("state"))) != 1 || time.Now().Unix() > st.Exp {
		fail("invalid or expired state")
		return
	}
	// RFC 9207: the answer must come from the server that was asked.
	if iss := q.Get("iss"); iss != "" && iss != w.auth.Issuer() {
		fail("answer from another issuer")
		return
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		fail("the sign-in server returned an error")
		return
	}
	idToken, err := w.exchange(r.Context(), q.Get("code"), st.Verifier)
	if err != nil {
		fail(err.Error())
		return
	}
	caller, err := w.auth.VerifyIDToken(r.Context(), idToken, ClientID, st.Nonce)
	if err != nil {
		fail(err.Error())
		return
	}
	id, err := w.newSession(caller)
	if err != nil {
		fail(err.Error())
		return
	}
	http.SetCookie(rw, w.cookie(w.sessionCookie(), id, "/", sessionTTL))
	http.Redirect(rw, r, st.Next, http.StatusSeeOther)
}

type endpoints struct{ AuthorizationEndpoint, TokenEndpoint string }

func (w *Web) metadata(ctx context.Context) (endpoints, error) {
	meta, err := w.auth.ServerMetadata(ctx)
	if err != nil {
		return endpoints{}, err
	}
	if meta == nil || meta.AuthorizationEndpoint == "" || meta.TokenEndpoint == "" {
		return endpoints{}, errors.New("the authorization server's metadata lacks endpoints")
	}
	return endpoints{meta.AuthorizationEndpoint, meta.TokenEndpoint}, nil
}

// exchange trades the code for an ID token. Errors never include the code or
// the response.
func (w *Web) exchange(ctx context.Context, code, verifier string) (string, error) {
	meta, err := w.metadata(ctx)
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier},
		"client_id": {ClientID}, "redirect_uri": {w.origin + callbackURL},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, meta.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errors.New("invalid token endpoint")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return "", errors.New("the token endpoint can't be reached")
	}
	defer resp.Body.Close()
	var out struct {
		IDToken string `json:"id_token"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the token endpoint answered HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || out.IDToken == "" {
		return "", errors.New("the token endpoint sent no ID token")
	}
	return out.IDToken, nil
}

// --- sessions and cookies ---

func (w *Web) newSession(c signin.Caller) (string, error) {
	id, err := randomText()
	if err != nil {
		return "", err
	}
	csrf, err := randomText()
	if err != nil {
		return "", err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	for k, s := range w.sessions {
		if now.After(s.exp) {
			delete(w.sessions, k)
		}
	}
	w.sessions[id] = &session{caller: c, csrf: csrf, exp: now.Add(sessionTTL)}
	return id, nil
}

// session returns the signed-in session of r, or nil.
func (w *Web) session(r *http.Request) *session {
	c, err := r.Cookie(w.sessionCookie())
	if err != nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.sessions[c.Value]
	if s == nil || time.Now().After(s.exp) {
		return nil
	}
	return s
}

// name is how the page addresses the person.
func (s *session) name() string {
	if s.caller.Email != "" {
		return s.caller.Email
	}
	return s.caller.User
}

func (w *Web) secure() bool { return strings.HasPrefix(w.origin, "https://") }

func (w *Web) sessionCookie() string {
	if w.secure() {
		return "__Host-alpaca_approvals"
	}
	return "alpaca_approvals"
}

// signInCookie names the cookie after its state, so that signing in from two
// tabs works.
func signInCookie(state string) string {
	sum := sha256.Sum256([]byte(state))
	return "alpaca_signin_" + base64.RawURLEncoding.EncodeToString(sum[:9])
}

func (w *Web) cookie(name, value, path string, ttl time.Duration) *http.Cookie {
	c := &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, Secure: w.secure(),
		// Lax, not Strict: the link is opened from another application, and
		// the authorization server may be on another site.
		SameSite: http.SameSiteLaxMode, MaxAge: int(ttl / time.Second)}
	if ttl < 0 {
		c.MaxAge = -1
	}
	return c
}

func (w *Web) mac(body string) []byte {
	m := hmac.New(sha256.New, w.key)
	m.Write([]byte(body))
	return m.Sum(nil)
}

func (w *Web) seal(st signInState) string {
	raw, _ := json.Marshal(st) // plain strings: cannot fail
	body := base64.RawURLEncoding.EncodeToString(raw)
	return body + "." + base64.RawURLEncoding.EncodeToString(w.mac(body))
}

func (w *Web) unseal(s string) (st signInState, ok bool) {
	body, sig, _ := strings.Cut(s, ".")
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, w.mac(body)) {
		return st, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || json.Unmarshal(raw, &st) != nil {
		return st, false
	}
	return st, true
}

// randomText returns 256 random bits as text.
func randomText() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
