package alpacamcp

import (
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
	// Now returns the current time for relative lookbacks. Default time.Now.
	Now func() time.Time
	// Logger receives warnings. Default: slog.Default().
	Logger *slog.Logger
}

// NewServer builds the MCP server: generated tools for every allowlisted
// operation in the active toolsets, plus the hand-written order, market data
// and documentation tools.
func NewServer(cfg Config, opts Options) (*mcp.Server, error) {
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
			addTool(server, t.mcpTool(), t.call)
		}
	}

	if active["trading"] {
		registerOrderTools(server, clients[SpecTrading])
	}
	if active["stock-data"] {
		registerHistoryTools(server, clients[SpecMarketData], stockHistoryTools, opts.Now)
	}
	if active["crypto-data"] {
		registerHistoryTools(server, clients[SpecMarketData], cryptoHistoryTools, opts.Now)
	}

	registerDocsTools(server, opts.Docs)
	return server, nil
}
