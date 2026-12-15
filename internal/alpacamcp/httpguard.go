package alpacamcp

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// HostOriginGuard protects the HTTP transports against DNS rebinding and
// cross-site requests. A request whose Host header is not allowed gets 421
// Misdirected Request; a request carrying an Origin header that is not
// allowed gets 403 Forbidden Origin. Requests without an Origin header (from
// non-browser clients) pass the origin check.
type HostOriginGuard struct {
	anyHost   bool
	hosts     map[string]bool // lower-case "host" or "host:port"
	anyOrigin bool
	origins   map[string]bool // lower-case "scheme://host[:port]"
}

var loopbackHosts = []string{"localhost", "127.0.0.1", "::1"}

// NewHostOriginGuard builds a guard. With no allowedHosts, only loopback
// hosts plus bindHost (when it is a specific address) are allowed. With no
// allowedOrigins, an Origin is allowed when its host is an allowed host.
// "*" in either list allows anything.
func NewHostOriginGuard(bindHost string, allowedHosts, allowedOrigins []string) *HostOriginGuard {
	g := &HostOriginGuard{hosts: map[string]bool{}, origins: map[string]bool{}}
	if len(allowedHosts) == 0 {
		for _, h := range loopbackHosts {
			g.hosts[h] = true
		}
		if b := normalizeHost(bindHost); b != "" && b != "0.0.0.0" && b != "::" {
			g.hosts[b] = true
		}
	}
	for _, h := range allowedHosts {
		if h = strings.TrimSpace(h); h == "*" {
			g.anyHost = true
		} else if h != "" {
			g.hosts[normalizeHost(h)] = true
		}
	}
	for _, o := range allowedOrigins {
		if o = strings.TrimSpace(o); o == "*" {
			g.anyOrigin = true
		} else if o != "" {
			g.origins[strings.ToLower(strings.TrimRight(o, "/"))] = true
		}
	}
	return g
}

// normalizeHost lower-cases a host and strips IPv6 brackets when there is no
// port.
func normalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	return h
}

// splitHostPort splits "host:port", "[::1]:port" or a bare host.
func splitHostPort(hp string) (host, port string) {
	if h, p, err := net.SplitHostPort(hp); err == nil {
		return normalizeHost(h), p
	}
	return normalizeHost(hp), ""
}

func (g *HostOriginGuard) hostAllowed(hostport string) bool {
	if g.anyHost {
		return true
	}
	host, port := splitHostPort(hostport)
	if host == "" {
		return false
	}
	if g.hosts[host] {
		return true
	}
	if port != "" {
		return g.hosts[net.JoinHostPort(host, port)] || g.hosts[host+":"+port]
	}
	return false
}

func (g *HostOriginGuard) originAllowed(origin string) bool {
	if g.anyOrigin {
		return true
	}
	o := strings.ToLower(strings.TrimRight(origin, "/"))
	if len(g.origins) > 0 {
		return g.origins[o]
	}
	u, err := url.Parse(o)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return g.hostAllowed(u.Host)
}

// Wrap returns next guarded by the host and origin checks.
func (g *HostOriginGuard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.hostAllowed(r.Host) {
			writePlain(w, http.StatusMisdirectedRequest, "Misdirected Request")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !g.originAllowed(origin) {
			writePlain(w, http.StatusForbidden, "Forbidden Origin")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writePlain(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg))
}
