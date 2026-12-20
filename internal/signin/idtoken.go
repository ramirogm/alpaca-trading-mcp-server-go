package signin

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// Issuer returns the authorization server's issuer identifier.
func (a *Auth) Issuer() string { return a.cfg.Issuer }

// ServerMetadata fetches the authorization server's metadata (RFC 8414). The
// result is nil, without an error, when the server has none.
func (a *Auth) ServerMetadata(ctx context.Context) (*oauthex.AuthServerMeta, error) {
	u, err := url.Parse(a.cfg.Issuer)
	if err != nil {
		return nil, err
	}
	// RFC 8414 §3.1: insert the well-known segment before the issuer's path.
	metaURL := u.Scheme + "://" + u.Host + "/.well-known/oauth-authorization-server" + strings.TrimRight(u.Path, "/")
	return oauthex.GetAuthServerMeta(ctx, metaURL, a.cfg.Issuer, a.cfg.HTTPClient)
}

// VerifyIDToken checks an OpenID Connect ID token issued to clientID, with the
// nonce sent in the authorization request, and returns who signed in. The
// Client field is left empty: it names the MCP client of a tool call.
func (a *Auth) VerifyIDToken(ctx context.Context, raw, clientID, nonce string) (Caller, error) {
	v := a.verifier
	claims := jwt.MapClaims{}
	tok, err := v.parser.ParseWithClaims(raw, claims, v.keys.KeyfuncCtx(ctx))
	if err != nil {
		return Caller{}, fmt.Errorf("ID token: %s", parseReason(err))
	}
	// An access token is signed with the same keys but says nothing about a
	// sign-in here.
	if typ, _ := tok.Header["typ"].(string); typ != "" && !strings.EqualFold(typ, "JWT") {
		return Caller{}, errors.New("ID token: wrong typ")
	}
	aud, err := claims.GetAudience()
	if err != nil || len(aud) != 1 || aud[0] != clientID {
		return Caller{}, errors.New("ID token: issued to another client (aud)")
	}
	got, _ := claims["nonce"].(string)
	if nonce == "" || subtle.ConstantTimeCompare([]byte(got), []byte(nonce)) != 1 {
		return Caller{}, errors.New("ID token: wrong nonce")
	}
	sub, _ := claims.GetSubject()
	if sub == "" {
		return Caller{}, errors.New("ID token: no sub")
	}
	email, _ := claims["email"].(string)
	return Caller{User: sub, Email: email}, nil
}
