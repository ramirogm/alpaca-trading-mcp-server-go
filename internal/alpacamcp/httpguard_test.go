package alpacamcp

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func guardStatus(g *HostOriginGuard, host, origin string) (int, string) {
	h := g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(299) }))
	req := httptest.NewRequest(http.MethodPost, "http://"+host+"/mcp", nil)
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestGuardExplicitLists(t *testing.T) {
	g := NewHostOriginGuard("127.0.0.1", []string{"mcp.example.com"}, []string{"https://trusted.example"})
	if code, body := guardStatus(g, "attacker.example", ""); code != 421 || body != "Misdirected Request" {
		t.Errorf("untrusted host: %d %q", code, body)
	}
	if code, body := guardStatus(g, "mcp.example.com", "https://attacker.example"); code != 403 || body != "Forbidden Origin" {
		t.Errorf("untrusted origin: %d %q", code, body)
	}
	if code, _ := guardStatus(g, "mcp.example.com", "https://trusted.example"); code != 299 {
		t.Errorf("trusted origin: %d", code)
	}
	if code, _ := guardStatus(g, "mcp.example.com:443", ""); code != 299 {
		t.Errorf("trusted host with port: %d", code)
	}
}

func TestGuardDefaultsToLoopback(t *testing.T) {
	g := NewHostOriginGuard("127.0.0.1", nil, nil)
	for _, host := range []string{"127.0.0.1", "127.0.0.1:8000", "localhost:8000", "[::1]:8000"} {
		if code, _ := guardStatus(g, host, ""); code != 299 {
			t.Errorf("loopback host %s: %d", host, code)
		}
	}
	if code, _ := guardStatus(g, "attacker.example", ""); code != 421 {
		t.Errorf("untrusted host: %d", code)
	}
	if code, _ := guardStatus(g, "localhost:8000", "http://localhost:3000"); code != 299 {
		t.Errorf("loopback origin: %d", code)
	}
	if code, _ := guardStatus(g, "localhost:8000", "https://evil.example"); code != 403 {
		t.Errorf("remote origin: %d", code)
	}
	if code, _ := guardStatus(g, "localhost:8000", "null"); code != 403 {
		t.Errorf("null origin: %d", code)
	}
}

func TestGuardWildcardAndBindHost(t *testing.T) {
	if code, _ := guardStatus(NewHostOriginGuard("0.0.0.0", []string{"*"}, []string{"*"}), "anything.example", "https://x.example"); code != 299 {
		t.Errorf("wildcards: %d", code)
	}
	if code, _ := guardStatus(NewHostOriginGuard("10.0.0.5", nil, nil), "10.0.0.5:8000", ""); code != 299 {
		t.Errorf("bind host should be allowed: %d", code)
	}
	if code, _ := guardStatus(NewHostOriginGuard("0.0.0.0", nil, nil), "0.0.0.0:8000", ""); code != 421 {
		t.Errorf("wildcard bind address must not be an allowed Host: %d", code)
	}
}

func TestLoadEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	content := "# comment\nexport ALPACA_TEST_A=one\nALPACA_TEST_B=\"two words\"\nALPACA_TEST_C=three # trailing\nALPACA_TEST_KEEP=from-file\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ALPACA_TEST_A", "ALPACA_TEST_B", "ALPACA_TEST_C"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	t.Setenv("ALPACA_TEST_KEEP", "from-env")
	if err := LoadEnvFile(path); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"ALPACA_TEST_A": "one", "ALPACA_TEST_B": "two words", "ALPACA_TEST_C": "three", "ALPACA_TEST_KEEP": "from-env",
	} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}
