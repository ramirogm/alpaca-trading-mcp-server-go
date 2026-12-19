// Package analytics sends MCP tool-call analytics to PostHog. It is off
// unless a project token is set.
//
// By default an event says which tool ran, for which client, how long it took
// and whether it failed, plus the intent and model the agent states. Tool
// arguments, results, error text and the text of confirmation prompts hold
// account and order data, so they are left out unless Config.Payloads is on.
package analytics

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/posthog/posthog-go/posthogmcpsdk/v2"
	posthog "github.com/posthog/posthog-go/v2"
	"github.com/posthog/posthog-go/v2/posthogmcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// DefaultHost is PostHog's US cloud. The EU one is https://eu.i.posthog.com.
const DefaultHost = posthog.DefaultEndpoint

// closeTimeout bounds how long shutdown waits to send queued events. Together
// with the HTTP transports' own shutdown timeout it stays under the 30 seconds
// ECS and Kubernetes allow.
const closeTimeout = 5 * time.Second

// Config says where events go and what they contain.
type Config struct {
	// Token is the PostHog project token. Empty turns analytics off.
	Token string
	// Host is the PostHog ingestion host. Empty means DefaultHost.
	Host string
	// Payloads also sends tool arguments, results, error text and
	// confirmation prompts.
	Payloads bool
}

// ConfigFromEnv reads the configuration from environment variables:
//
//	ALPACA_MCP_POSTHOG_TOKEN     project token; empty turns analytics off
//	ALPACA_MCP_POSTHOG_HOST      ingestion host, default DefaultHost
//	ALPACA_MCP_POSTHOG_PAYLOADS  "true" also sends arguments and results
//
// The names carry this server's prefix so that a POSTHOG_PROJECT_TOKEN
// exported for another project does not turn analytics on here.
func ConfigFromEnv() (Config, error) {
	cfg := Config{
		Token: strings.TrimSpace(os.Getenv("ALPACA_MCP_POSTHOG_TOKEN")),
		Host:  strings.TrimSpace(os.Getenv("ALPACA_MCP_POSTHOG_HOST")),
	}
	if v := strings.TrimSpace(os.Getenv("ALPACA_MCP_POSTHOG_PAYLOADS")); v != "" {
		var err error
		if cfg.Payloads, err = strconv.ParseBool(v); err != nil {
			return Config{}, fmt.Errorf("ALPACA_MCP_POSTHOG_PAYLOADS=%q: want true or false", v)
		}
	}
	return cfg, nil
}

// Install adds analytics to server and returns a function that sends the
// queued events and stops. Call it before the server accepts requests. With no
// token it changes nothing.
func Install(server *mcp.Server, cfg Config, name, version string, logger *slog.Logger) (closeFn func(), err error) {
	if cfg.Token == "" {
		return func() {}, nil
	}
	if cfg.Host == "" {
		cfg.Host = DefaultHost
	}
	u, err := url.Parse(cfg.Host)
	if err != nil || u.Host == "" || (u.Scheme != "https" && (u.Scheme != "http" || !signin.IsLoopback(u.Hostname()))) {
		return nil, fmt.Errorf("PostHog host %q: want an https:// URL", cfg.Host)
	}
	client, err := posthog.NewWithConfig(cfg.Token, posthog.Config{
		Endpoint:        cfg.Host,
		Logger:          slogLogger{logger},
		ShutdownTimeout: closeTimeout,
	})
	if err != nil {
		return nil, err
	}
	posthogmcpsdk.Instrument(server,
		posthogmcp.New(client, posthogmcp.WithCaptureErrorMessages(cfg.Payloads)),
		posthogmcpsdk.WithServerInfo(name, version),
		posthogmcpsdk.WithIdentity(identify),
		posthogmcpsdk.WithCaptureParameters(cfg.Payloads),
		// Also covers what a confirmation prompt says.
		posthogmcpsdk.WithCaptureResponses(cfg.Payloads),
		// Every transport this server offers carries a session, so calls
		// are grouped without adding a handle to tool results.
		posthogmcpsdk.WithConversationID(false),
		posthogmcpsdk.WithErrorHandler(func(_ context.Context, err error) {
			logger.Warn("analytics", "error", err)
		}),
	)
	return func() {
		if err := client.Close(); err != nil {
			logger.Warn("analytics: some events were not sent", "error", err)
		}
	}, nil
}

// identify names the signed-in user by their opaque ID in the authorization
// server. Their email stays here. Without sign-in, calls are anonymous.
func identify(ctx context.Context, req *mcp.CallToolRequest) (posthogmcpsdk.Identity, error) {
	caller, _ := signin.CallerFrom(ctx, req.Extra)
	return posthogmcpsdk.Identity{DistinctID: caller.User}, nil
}

// slogLogger sends the PostHog client's log lines to a slog.Logger.
type slogLogger struct{ l *slog.Logger }

func (s slogLogger) Debugf(f string, a ...any) { s.l.Debug("posthog: " + fmt.Sprintf(f, a...)) }
func (s slogLogger) Logf(f string, a ...any)   { s.l.Info("posthog: " + fmt.Sprintf(f, a...)) }
func (s slogLogger) Warnf(f string, a ...any)  { s.l.Warn("posthog: " + fmt.Sprintf(f, a...)) }
func (s slogLogger) Errorf(f string, a ...any) { s.l.Error("posthog: " + fmt.Sprintf(f, a...)) }
