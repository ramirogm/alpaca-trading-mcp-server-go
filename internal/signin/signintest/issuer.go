// Package signintest provides a fake authorization server for tests: it
// publishes a JWKS at /api/auth/jwks and signs RFC 9068 access tokens. It also
// answers OpenID Connect sign-ins, without asking for a password.
package signintest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Issuer is a fake authorization server: it publishes a JWKS and signs
// access tokens with an Ed25519 key.
type Issuer struct {
	*httptest.Server
	Priv ed25519.PrivateKey
	Pub  ed25519.PublicKey
	KID  string

	mu    sync.Mutex
	user  [2]string // sub and email of whoever signs in
	codes map[string]url.Values
	// EditIDToken, when set, changes the claims of ID tokens.
	EditIDToken func(jwt.MapClaims)
}

// SignInAs makes the next sign-ins those of this person. The default is
// user-alice, as in Claims.
func (i *Issuer) SignInAs(sub, email string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.user = [2]string{sub, email}
}

// New starts an issuer that serves until the test ends.
func New(t testing.TB) *Issuer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	iss := &Issuer{Priv: priv, Pub: pub, KID: "test-key-1", codes: map[string]url.Values{}}
	iss.SignInAs("user-alice", "alice@example.com")
	iss.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server/api/auth":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": iss.IssuerURL(), "authorization_endpoint": iss.IssuerURL() + "/oauth2/authorize",
				"token_endpoint": iss.IssuerURL() + "/oauth2/token", "jwks_uri": iss.IssuerURL() + "/jwks",
				"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
			})
			return
		case "/api/auth/oauth2/authorize":
			iss.authorize(w, r)
			return
		case "/api/auth/oauth2/token":
			iss.token(t, w, r)
			return
		case "/api/auth/jwks":
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "use": "sig", "kid": iss.KID,
			"x": base64.RawURLEncoding.EncodeToString(pub),
		}}})
	}))
	iss.Start()
	t.Cleanup(iss.Close)
	return iss
}

// authorize signs the current person in at once and redirects with a code.
func (i *Issuer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	i.mu.Lock()
	defer i.mu.Unlock()
	code := rand.Text()
	q.Set("sub", i.user[0])
	q.Set("email", i.user[1])
	i.codes[code] = q
	back := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {i.IssuerURL()}}
	http.Redirect(w, r, q.Get("redirect_uri")+"?"+back.Encode(), http.StatusFound)
}

// token trades a code for an ID token, checking PKCE as a real server does.
func (i *Issuer) token(t testing.TB, w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	q := i.codes[r.PostFormValue("code")]
	delete(i.codes, r.PostFormValue("code"))
	i.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	if q == nil || base64.RawURLEncoding.EncodeToString(sum[:]) != q.Get("code_challenge") ||
		r.PostFormValue("redirect_uri") != q.Get("redirect_uri") || r.PostFormValue("client_id") != q.Get("client_id") {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	claims := jwt.MapClaims{"iss": i.IssuerURL(), "sub": q.Get("sub"), "email": q.Get("email"), "aud": q.Get("client_id"),
		"nonce": q.Get("nonce"), "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix()}
	if i.EditIDToken != nil {
		i.EditIDToken(claims)
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	tok.Header["kid"] = i.KID
	raw, err := tok.SignedString(i.Priv)
	if err != nil {
		t.Error(err)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id_token": raw, "access_token": "unused", "token_type": "Bearer"})
}

// IssuerURL is the issuer identifier (iss).
func (i *Issuer) IssuerURL() string { return i.URL + "/api/auth" }

// Claims returns valid claims for resource: user-alice, signed in with
// Claude Code, scope alpaca.
func (i *Issuer) Claims(resource string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"iss":       i.IssuerURL(),
		"sub":       "user-alice",
		"aud":       []string{resource},
		"azp":       "https://claude.ai/oauth/claude-code-client-metadata",
		"email":     "alice@example.com",
		"scope":     "alpaca offline_access",
		"iat":       now.Unix(),
		"exp":       now.Add(15 * time.Minute).Unix(),
		"client_id": "https://claude.ai/oauth/claude-code-client-metadata",
	}
}

// Sign signs claims as an at+jwt with the issuer's key.
func (i *Issuer) Sign(t testing.TB, c jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, c)
	tok.Header["typ"] = "at+jwt"
	tok.Header["kid"] = i.KID
	s, err := tok.SignedString(i.Priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
