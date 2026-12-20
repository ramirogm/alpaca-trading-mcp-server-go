// Package approval lets a person approve money-moving tool calls on a web
// page instead of in the MCP client.
//
// A form shown by the client is answered by the client, so the server cannot
// tell a person's tick from one the client made up. Here the answer comes
// from the person's browser straight to this server:
//
//   - the tool call is recorded as a pending Request (Store), and the client
//     is given a link to its page (URL-mode elicitation);
//   - the page (Web) signs the person in with the authorization server and
//     shows the request only to the person whose call it is;
//   - the tool runs only when the store says that person approved exactly that
//     call. What the client claims is never taken as approval.
//
// internal/alpacamcp/webapproval.go connects this to the tools.
package approval

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// Config configures web approval. The zero value is off.
type Config struct {
	Enabled bool
	// URL is the origin people's browsers reach the approval pages at, such
	// as https://localhost:8443. Empty means the origin of the public MCP URL.
	URL string
	// CertFile and KeyFile, when set, serve the pages over HTTPS on URL's
	// port. Without them the pages share the MCP server's port.
	CertFile, KeyFile string
}

// ConfigFromEnv reads the configuration from environment variables:
//
//	ALPACA_MCP_WEB_APPROVAL       "true" turns web approval on
//	ALPACA_MCP_APPROVAL_URL       origin of the pages
//	ALPACA_MCP_APPROVAL_TLS_CERT  PEM certificate file
//	ALPACA_MCP_APPROVAL_TLS_KEY   PEM key file
//
// A value that is neither true nor false is an error, so that a typo cannot
// leave approval off unnoticed.
func ConfigFromEnv() (Config, error) {
	get := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	cfg := Config{
		URL:      get("ALPACA_MCP_APPROVAL_URL"),
		CertFile: get("ALPACA_MCP_APPROVAL_TLS_CERT"),
		KeyFile:  get("ALPACA_MCP_APPROVAL_TLS_KEY"),
	}
	switch v := strings.ToLower(get("ALPACA_MCP_WEB_APPROVAL")); v {
	case "", "false", "0", "no", "off":
	case "true", "1", "yes", "on":
		cfg.Enabled = true
	default:
		return Config{}, fmt.Errorf("ALPACA_MCP_WEB_APPROVAL=%q: want true or false", v)
	}
	return cfg, nil
}

// Resolve checks cfg and fills in URL from resource, the public MCP URL.
func (c Config) Resolve(resource string) (Config, error) {
	raw := c.URL
	if raw == "" {
		r, err := url.Parse(resource)
		if err != nil {
			return c, fmt.Errorf("public URL: %w", err)
		}
		raw = r.Scheme + "://" + r.Host
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return c, fmt.Errorf("ALPACA_MCP_APPROVAL_URL %q must be an http(s) URL", raw)
	}
	if strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return c, fmt.Errorf("ALPACA_MCP_APPROVAL_URL %q must be only a scheme, host and port", raw)
	}
	if u.Scheme == "http" && !signin.IsLoopback(u.Hostname()) {
		return c, fmt.Errorf("ALPACA_MCP_APPROVAL_URL %q must use https off this machine", raw)
	}
	if (c.CertFile == "") != (c.KeyFile == "") {
		return c, errors.New("set both ALPACA_MCP_APPROVAL_TLS_CERT and ALPACA_MCP_APPROVAL_TLS_KEY, or neither")
	}
	if c.CertFile != "" && u.Scheme != "https" {
		return c, errors.New("ALPACA_MCP_APPROVAL_TLS_CERT needs an https ALPACA_MCP_APPROVAL_URL, such as https://localhost:8443")
	}
	c.URL = canonicalOrigin(u)
	return c, nil
}

// Port is the port in URL.
func (c Config) Port() string {
	u, err := url.Parse(c.URL)
	if err != nil {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

// canonicalOrigin is u's origin as browsers write it: lower case, without
// the scheme's default port.
func canonicalOrigin(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host
}
