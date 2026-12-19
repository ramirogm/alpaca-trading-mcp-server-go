package analytics

import (
	"log/slog"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("ALPACA_MCP_POSTHOG_TOKEN", "")
	t.Setenv("ALPACA_MCP_POSTHOG_HOST", "")
	t.Setenv("ALPACA_MCP_POSTHOG_PAYLOADS", "")
	// PostHog's usual variable does not turn analytics on.
	t.Setenv("POSTHOG_PROJECT_TOKEN", "phc_other")
	if cfg, err := ConfigFromEnv(); err != nil || cfg != (Config{}) {
		t.Errorf("empty environment: %+v, %v", cfg, err)
	}
	t.Setenv("ALPACA_MCP_POSTHOG_TOKEN", " phc_x ")
	t.Setenv("ALPACA_MCP_POSTHOG_PAYLOADS", "true")
	if cfg, err := ConfigFromEnv(); err != nil || cfg != (Config{Token: "phc_x", Payloads: true}) {
		t.Errorf("got %+v, %v", cfg, err)
	}
	t.Setenv("ALPACA_MCP_POSTHOG_PAYLOADS", "flase")
	if _, err := ConfigFromEnv(); err == nil {
		t.Error("a typo in ALPACA_MCP_POSTHOG_PAYLOADS was accepted")
	}
}

func TestInstallChecksHost(t *testing.T) {
	for host, ok := range map[string]bool{
		"":                           true,
		"https://eu.i.posthog.com":   true,
		"http://127.0.0.1:9":         true,
		"http://posthog.example.com": false,
		"eu.i.posthog.com":           false,
	} {
		server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, nil)
		closeFn, err := Install(server, Config{Token: "phc_x", Host: host}, "t", "0", slog.New(slog.DiscardHandler))
		if (err == nil) != ok {
			t.Errorf("host %q: err = %v, want ok = %v", host, err, ok)
		}
		if err == nil {
			closeFn()
		}
	}
}
