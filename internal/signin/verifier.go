package signin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/time/rate"
)

// allowedAlgs are the JWS algorithms accepted for access tokens. Never
// "none", and never an HMAC algorithm, which would let anyone holding the
// public key forge tokens.
var allowedAlgs = []string{"EdDSA", "ES256", "RS256"}

// Verifier checks JWT access tokens (RFC 9068) issued by the configured
// authorization server for this server.
type Verifier struct {
	issuer   string
	resource string
	keys     keyfunc.Keyfunc
	parser   *jwt.Parser
	logger   *slog.Logger
}

// NewVerifier builds a Verifier whose JWKS cache lives until ctx is done.
// The JWKS is refetched hourly and when a token names an unknown key ID
// (at most once every few seconds).
func NewVerifier(ctx context.Context, cfg Config) (*Verifier, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	limit := cfg.jwksLimit
	if limit == 0 {
		limit = 5 * time.Second
	}
	logger := cfg.Logger
	keys, err := keyfunc.NewDefaultOverrideCtx(ctx, []string{cfg.JWKSURL}, keyfunc.Override{
		Client:            cfg.HTTPClient,
		HTTPTimeout:       10 * time.Second,
		RefreshInterval:   time.Hour,
		RefreshUnknownKID: rate.NewLimiter(rate.Every(limit), 1),
		RateLimitWaitMax:  limit,
		RefreshErrorHandlerFunc: func(u string) func(context.Context, error) {
			return func(_ context.Context, err error) {
				logger.Warn("could not fetch the authorization server's signing keys", "url", u, "error", err)
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("JWKS: %w", err)
	}
	return &Verifier{
		issuer:   cfg.Issuer,
		resource: cfg.Resource,
		keys:     keys,
		parser: jwt.NewParser(
			jwt.WithValidMethods(allowedAlgs),
			jwt.WithIssuer(cfg.Issuer),
			jwt.WithLeeway(ClockSkew),
			jwt.WithExpirationRequired(),
			jwt.WithIssuedAt(),
		),
		logger: cfg.Logger,
	}, nil
}

// Verify is an auth.TokenVerifier. Every failure unwraps to
// auth.ErrInvalidToken, which RequireBearerToken turns into 401
// invalid_token. The reason is logged with the request path; the token
// itself never is.
func (v *Verifier) Verify(ctx context.Context, token string, r *http.Request) (*auth.TokenInfo, error) {
	info, reason := v.check(ctx, token)
	if reason != "" {
		path := ""
		if r != nil {
			path = r.URL.Path
		}
		v.logger.Info("rejected access token", "path", path, "reason", reason)
		return nil, fmt.Errorf("%w: %s", auth.ErrInvalidToken, reason)
	}
	return info, nil
}

// check returns the token's info, or a short reason it was rejected.
func (v *Verifier) check(ctx context.Context, raw string) (*auth.TokenInfo, string) {
	claims := jwt.MapClaims{}
	tok, err := v.parser.ParseWithClaims(raw, claims, v.keys.KeyfuncCtx(ctx))
	if err != nil {
		return nil, parseReason(err)
	}
	if typ, _ := tok.Header["typ"].(string); !strings.EqualFold(typ, "at+jwt") && !strings.EqualFold(typ, "application/at+jwt") {
		return nil, "not an access token (typ is not at+jwt)"
	}
	aud, err := claims.GetAudience()
	if err != nil || !oauthex.MatchesResource(aud, v.resource) {
		return nil, "token is for another resource (aud)"
	}
	sub, _ := claims.GetSubject()
	if sub == "" {
		return nil, "token has no sub"
	}
	client, _ := claims["client_id"].(string)
	if client == "" {
		client, _ = claims["azp"].(string)
	}
	if client == "" {
		return nil, "token has no client_id or azp"
	}
	exp, err := claims.GetExpirationTime()
	if err != nil || exp == nil {
		return nil, "token has no exp"
	}
	extra := map[string]any{ClientIDKey: client}
	if email, _ := claims["email"].(string); email != "" {
		extra[EmailKey] = email
	}
	// The scope check is left to RequireBearerToken, which answers a missing
	// scope with 403 insufficient_scope so the client can ask for it.
	return &auth.TokenInfo{
		UserID:     sub,
		Scopes:     scopes(claims),
		Expiration: exp.Time,
		Extra:      extra,
	}, ""
}

// scopes reads the scope claim: a space-separated string (RFC 9068), or a
// list as some servers emit.
func scopes(c jwt.MapClaims) []string {
	switch s := c["scope"].(type) {
	case string:
		return strings.Fields(s)
	case []any:
		out := make([]string, 0, len(s))
		for _, x := range s {
			if str, ok := x.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

func parseReason(err error) string {
	switch {
	case errors.Is(err, jwt.ErrTokenMalformed):
		return "malformed token"
	case errors.Is(err, jwt.ErrTokenExpired):
		return "token expired"
	case errors.Is(err, jwt.ErrTokenNotValidYet), errors.Is(err, jwt.ErrTokenUsedBeforeIssued):
		return "token not valid yet"
	case errors.Is(err, jwt.ErrTokenInvalidIssuer):
		return "token from another issuer (iss)"
	case errors.Is(err, jwt.ErrTokenRequiredClaimMissing):
		return "token is missing a required claim"
	case errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return "bad signature or disallowed algorithm"
	case errors.Is(err, jwt.ErrTokenUnverifiable), errors.Is(err, keyfunc.ErrKeyfunc):
		return "unknown signing key"
	}
	return "invalid token"
}
