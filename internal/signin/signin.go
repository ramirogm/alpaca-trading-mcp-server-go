// Package signin adds optional OAuth sign-in to the HTTP transports.
//
// The MCP server acts as an OAuth 2.1 resource server (MCP authorization,
// RFC 9728). A separate authorization server (authserver/ in this repository)
// signs people in and issues short-lived JWT access tokens (RFC 9068) whose
// audience is this server's public URL. This package:
//
//   - checks those tokens on every HTTP request (Verifier, Protect);
//   - answers requests without a valid token with 401 and a
//     WWW-Authenticate challenge that points at the protected-resource
//     metadata, so MCP clients start sign-in by themselves;
//   - serves that metadata (Routes);
//   - writes one audit line per tool call with the signed-in user and the
//     client (AuditMiddleware).
//
// Tokens, Authorization headers and tool arguments are never logged.
package signin

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// Scope is the OAuth scope a token needs to use this server.
const Scope = "alpaca"

// ResourceName is shown by clients and on the consent screen.
const ResourceName = "Alpaca MCP Server"

// Keys of auth.TokenInfo.Extra set by the verifier.
const (
	ClientIDKey = "client_id"
	EmailKey    = "email"
)

// ClockSkew is the tolerance applied to exp, nbf and iat.
const ClockSkew = 30 * time.Second

// Config turns sign-in on. Issuer and Resource are required.
type Config struct {
	// Issuer is the authorization server's issuer identifier, for example
	// http://localhost:3000/api/auth. A token's iss must equal it exactly.
	Issuer string
	// Resource is this server's public MCP URL, for example
	// http://localhost:8000/mcp. A token's aud must contain it.
	Resource string
	// JWKSURL is where the issuer publishes its signing keys.
	// Default: Issuer + "/jwks".
	JWKSURL string
	// HTTPClient fetches the JWKS and the authorization server metadata.
	// Default: a client with a 10 s timeout.
	HTTPClient *http.Client
	// Logger receives rejected-token lines and JWKS errors.
	// Default: slog.Default().
	Logger *slog.Logger

	// jwksLimit overrides how often an unknown key ID may trigger a JWKS
	// refetch (tests).
	jwksLimit time.Duration
}

// Auth is sign-in for one MCP endpoint.
type Auth struct {
	cfg      Config
	verifier *Verifier
	prmURL   string
	logger   *slog.Logger
}

// New validates cfg and starts the JWKS cache. The cache stops when ctx is
// done. An unreachable JWKS is not an error: keys are fetched again when the
// first token arrives, so the two servers can start in any order.
func New(ctx context.Context, cfg Config) (*Auth, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if err := checkURL("auth issuer", cfg.Issuer); err != nil {
		return nil, err
	}
	if err := checkURL("public URL", cfg.Resource); err != nil {
		return nil, err
	}
	if cfg.JWKSURL == "" {
		cfg.JWKSURL = strings.TrimRight(cfg.Issuer, "/") + "/jwks"
	}
	if err := checkURL("JWKS URL", cfg.JWKSURL); err != nil {
		return nil, err
	}
	prm, err := ResourceMetadataURL(cfg.Resource)
	if err != nil {
		return nil, err
	}
	v, err := NewVerifier(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Auth{cfg: cfg, verifier: v, prmURL: prm, logger: cfg.Logger}, nil
}

// Verifier returns the token verifier.
func (a *Auth) Verifier() *Verifier { return a.verifier }

// ResourceMetadataURL returns the URL of the protected-resource metadata.
func (a *Auth) ResourceMetadataURL() string { return a.prmURL }

// Protect returns h behind the bearer-token check. A request without a valid
// token gets 401 with a WWW-Authenticate challenge naming the resource
// metadata; a token without the alpaca scope gets 403 insufficient_scope.
// The TokenInfo of an accepted token is in the request context and reaches
// tool handlers as mcp.RequestExtra.TokenInfo.
func (a *Auth) Protect(h http.Handler) http.Handler {
	require := auth.RequireBearerToken(a.verifier.Verify, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: a.prmURL,
		Scopes:              []string{Scope},
		ClockSkew:           ClockSkew,
	})(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f := strings.Fields(r.Header.Get("Authorization")); len(f) != 2 || !strings.EqualFold(f[0], "bearer") {
			a.logger.Info("sign-in required: request without a bearer token", "method", r.Method, "path", r.URL.Path)
		}
		require.ServeHTTP(w, r)
	})
}

// Metadata returns the protected-resource metadata (RFC 9728).
func (a *Auth) Metadata() *oauthex.ProtectedResourceMetadata {
	return &oauthex.ProtectedResourceMetadata{
		Resource:               a.cfg.Resource,
		AuthorizationServers:   []string{a.cfg.Issuer},
		ScopesSupported:        []string{Scope, "offline_access"},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           ResourceName,
	}
}

// Routes serves the protected-resource metadata on mux, at the path-inserted
// URL for the public resource (RFC 9728 §3.1), at the same for localPath when
// it differs (a proxy that strips a prefix), and at the root well-known path.
// wrap, when not nil, wraps the handler (for the Host/Origin guard).
func (a *Auth) Routes(mux *http.ServeMux, localPath string, wrap func(http.Handler) http.Handler) {
	var h http.Handler = auth.ProtectedResourceMetadataHandler(a.Metadata())
	if wrap != nil {
		h = wrap(h)
	}
	const base = "/.well-known/oauth-protected-resource"
	u, _ := url.Parse(a.cfg.Resource) // checked in New
	seen := map[string]bool{}
	for _, p := range []string{base, base + strings.TrimRight(u.Path, "/"), base + strings.TrimRight(localPath, "/")} {
		if !seen[p] {
			seen[p] = true
			mux.Handle(p, h)
		}
	}
}

// CheckAuthServer fetches the authorization server metadata and warns when
// it cannot be reached or does not look right. It never fails: the
// authorization server may simply not have started yet.
func (a *Auth) CheckAuthServer(ctx context.Context) {
	u, err := url.Parse(a.cfg.Issuer)
	if err != nil {
		return
	}
	// RFC 8414 §3.1: insert the well-known segment before the issuer's path.
	metaURL := u.Scheme + "://" + u.Host + "/.well-known/oauth-authorization-server" + strings.TrimRight(u.Path, "/")
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	meta, err := oauthex.GetAuthServerMeta(ctx, metaURL, a.cfg.Issuer, a.cfg.HTTPClient)
	switch {
	case err != nil:
		a.logger.Warn("authorization server not reachable yet; sign-in fails until it is", "issuer", a.cfg.Issuer, "error", err)
	case meta == nil:
		a.logger.Warn("authorization server has no metadata at the expected URL", "url", metaURL)
	default:
		if !meta.ClientIDMetadataDocumentSupported {
			a.logger.Warn("authorization server does not advertise CIMD; Claude Code and opencode will not sign in", "issuer", a.cfg.Issuer)
		}
		if !contains(meta.TokenEndpointAuthMethodsSupported, "none") {
			a.logger.Warn("authorization server does not allow public clients (token auth method \"none\")", "issuer", a.cfg.Issuer)
		}
		a.logger.Info("authorization server reachable", "issuer", a.cfg.Issuer)
	}
}

// ResourceMetadataURL returns the RFC 9728 metadata URL for a resource:
// the well-known segment inserted between the host and the path.
func ResourceMetadataURL(resource string) (string, error) {
	u, err := url.Parse(resource)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid resource URL %q", resource)
	}
	return u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource" + strings.TrimRight(u.Path, "/"), nil
}

// checkURL requires an absolute http(s) URL, and https unless the host is
// loopback: OAuth tokens must not cross a network in the clear.
func checkURL(what, raw string) error {
	if raw == "" {
		return fmt.Errorf("%s is required for sign-in", what)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("%s %q must be an absolute http(s) URL", what, raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s %q must not have a query or fragment", what, raw)
	}
	if u.Scheme == "http" && !IsLoopback(u.Hostname()) {
		return fmt.Errorf("%s %q uses http on a non-loopback host; sign-in needs https there (put a TLS reverse proxy in front)", what, raw)
	}
	return nil
}

// IsLoopback reports whether host is localhost or a loopback IP.
func IsLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// Caller identifies who is behind a request.
type Caller struct {
	User   string // the token's sub
	Email  string // the token's email claim, if any
	Client string // the OAuth client ID (a CIMD URL for Claude Code and opencode)
}

// CallerFrom returns the signed-in caller of an MCP request, from the
// request's TokenInfo or, failing that, from ctx. ok is false when the
// request carries no token (sign-in off, or stdio).
func CallerFrom(ctx context.Context, extra *mcp.RequestExtra) (c Caller, ok bool) {
	var ti *auth.TokenInfo
	if extra != nil {
		ti = extra.TokenInfo
	}
	if ti == nil && ctx != nil {
		ti = auth.TokenInfoFromContext(ctx)
	}
	if ti == nil {
		return Caller{}, false
	}
	c.User = ti.UserID
	c.Client, _ = ti.Extra[ClientIDKey].(string)
	c.Email, _ = ti.Extra[EmailKey].(string)
	return c, true
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
