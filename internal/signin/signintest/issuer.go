// Package signintest provides a fake authorization server for tests: it
// publishes a JWKS at /api/auth/jwks and signs RFC 9068 access tokens.
package signintest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
}

// New starts an issuer that serves until the test ends.
func New(t testing.TB) *Issuer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	iss := &Issuer{Priv: priv, Pub: pub, KID: "test-key-1"}
	iss.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/jwks" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "use": "sig", "kid": iss.KID,
			"x": base64.RawURLEncoding.EncodeToString(pub),
		}}})
	}))
	t.Cleanup(iss.Close)
	return iss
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
