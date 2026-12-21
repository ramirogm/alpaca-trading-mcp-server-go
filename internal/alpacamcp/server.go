package alpacamcp

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Options customizes NewServer. The zero value is ready to use.
type Options struct {
	// HTTPClient is used for Alpaca API calls. Default: 30s timeout.
	HTTPClient *http.Client
	// Docs answers the documentation tools. Default: Alpaca's ReadMe MCP.
	Docs DocsCaller
	// Now returns the current time for relative lookbacks and confirmation
	// expiry. Default time.Now.
	Now func() time.Time
	// Logger receives warnings. Default: slog.Default().
	Logger *slog.Logger
	// WebApproval makes money-moving tools wait for approval on a web page.
	// It needs Config.ConfirmOrders and signed-in callers. Nil means the
	// client shows a form instead.
	WebApproval *WebApproval
}

// NewServer builds the MCP server: generated tools for every allowlisted
// operation in the active toolsets, plus the hand-written order, market data
// and documentation tools, and the ones with an interactive view (apps.go).
func NewServer(cfg Config, opts Options) (*mcp.Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: DefaultHTTPTimeout}
	}
	if opts.Docs == nil {
		opts.Docs = &ReadMeCaller{URL: DefaultReadMeMCPURL}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if cfg.DataBaseURL == "" {
		cfg.DataBaseURL = MarketDataBaseURL
	}

	active, unknown := activeToolsets(cfg.Toolsets)
	if len(unknown) > 0 {
		opts.Logger.Warn("ignoring unknown toolsets",
			"unknown", strings.Join(unknown, ","), "known", strings.Join(ToolsetNames(), ","))
	}
	specOps := ActiveOperations(active)

	server := mcp.NewServer(&mcp.Implementation{Name: ServerName, Title: ServerName, Version: Version}, nil)

	clients := map[string]*apiClient{
		SpecTrading:    newAPIClient(cfg.TradingURL(), cfg, opts.HTTPClient),
		SpecMarketData: newAPIClient(cfg.DataBaseURL, cfg, opts.HTTPClient),
	}

	preview := &previewer{
		paper:   cfg.Paper,
		trading: clients[SpecTrading],
		data:    clients[SpecMarketData],
	}
	var gate *confirmGate
	if cfg.ConfirmOrders {
		var key []byte
		if cfg.ConfirmKey != "" {
			k, err := base64.StdEncoding.DecodeString(cfg.ConfirmKey)
			if err != nil || len(k) < 16 {
				return nil, fmt.Errorf("ALPACA_MCP_CONFIRM_KEY must be base64 of at least 16 bytes")
			}
			key = k
			// Used confirmations are remembered in this process only.
			opts.Logger.Warn("ALPACA_MCP_CONFIRM_KEY is set: confirmations stay valid across restarts, " +
				"but which ones were used is kept in memory only, so after a restart a confirmation " +
				"approved in the last 10 minutes could be accepted again; run one process only")
		}
		g, err := newConfirmGate(key, opts.Now, opts.Logger, preview)
		if err != nil {
			return nil, err
		}
		if opts.WebApproval != nil {
			w := &webGate{WebApproval: *opts.WebApproval, preview: g.preview, logger: opts.Logger}
			if w.Wait == 0 {
				w.Wait = defaultApprovalWait
			}
			g.web = w
		}
		gate = g
	} else if opts.WebApproval != nil {
		return nil, errors.New("web approval needs order confirmation on (ALPACA_CONFIRM_ORDERS)")
	}
	gateFor := func(name string) *confirmGate {
		if needsApproval(name) {
			return gate
		}
		return nil
	}

	for _, spec := range []string{SpecTrading, SpecMarketData} {
		allowed := specOps[spec]
		if len(allowed) == 0 {
			continue
		}
		doc, err := LoadSpec(spec)
		if err != nil {
			return nil, err
		}
		ops := Operations(doc)
		ids := make([]string, 0, len(allowed))
		for id := range allowed {
			if !OverrideOperationIDs[id] {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			op, ok := ops[id]
			if !ok {
				return nil, fmt.Errorf("operation %q is in a toolset but not in the %s spec", id, spec)
			}
			def, ok := Tools[id]
			if !ok {
				return nil, fmt.Errorf("operation %q has no tool definition in registry.go", id)
			}
			t, err := buildGenTool(doc, op, def, clients[spec])
			if err != nil {
				return nil, err
			}
			tool, err := t.mcpTool()
			if err != nil {
				return nil, err
			}
			addGatedTool(server, tool, t.call, gateFor(def.Name))
		}
	}

	if active["trading"] {
		registerOrderTools(server, clients[SpecTrading], gate)
	}
	if active["stock-data"] {
		registerHistoryTools(server, clients[SpecMarketData], stockHistoryTools, opts.Now)
	}
	if active["crypto-data"] {
		registerHistoryTools(server, clients[SpecMarketData], cryptoHistoryTools, opts.Now)
	}

	registerAppTools(server, active, preview, opts.Now)
	registerDocsTools(server, opts.Docs)
	return server, nil
}
