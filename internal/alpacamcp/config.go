package alpacamcp

import (
	"os"
	"strings"
)

// Base URLs for Alpaca's APIs.
const (
	PaperTradingBaseURL = "https://paper-api.alpaca.markets"
	LiveTradingBaseURL  = "https://api.alpaca.markets"
	MarketDataBaseURL   = "https://data.alpaca.markets"
)

// Config holds everything the server needs to talk to Alpaca.
type Config struct {
	APIKey    string
	SecretKey string

	// Paper selects the paper trading API. It defaults to true.
	Paper bool

	// TradingBaseURL overrides the trading API base URL. When empty, the paper
	// or live URL is chosen from Paper.
	TradingBaseURL string

	// DataBaseURL is the market data API base URL.
	DataBaseURL string

	// Toolsets limits which toolsets are enabled. Nil means all of them.
	Toolsets []string

	// UserAgent is sent with every Alpaca request. Empty means no
	// User-Agent header at all.
	UserAgent string

	// ConfirmOrders makes order, replace, close and exercise tools ask the
	// person to confirm before anything is sent to Alpaca (see confirm.go).
	// ConfigFromEnv turns it on by default.
	ConfirmOrders bool

	// ConfirmKey is the base64 HMAC key that signs confirmation state. Empty
	// means a random key per process; set it when several instances share
	// traffic.
	ConfirmKey string
}

// ConfigFromEnv reads the configuration from environment variables, using the
// same names as the upstream Python server:
//
//	ALPACA_API_KEY, ALPACA_SECRET_KEY  credentials (required)
//	ALPACA_PAPER_TRADE                 "true" (default) or "false"
//	ALPACA_TOOLSETS                    comma-separated toolsets, default all
//	DATA_API_URL                       market data base URL override
//	TRADING_API_URL                    trading base URL override (Go port only)
//	ALPACA_MCP_USER_AGENT              User-Agent override; "" sends none
//	ALPACA_CONFIRM_ORDERS              "true" (default) or "false" (Go port only)
//	ALPACA_MCP_CONFIRM_KEY             base64 key for confirmation state (Go port only)
func ConfigFromEnv() Config {
	cfg := Config{
		APIKey:         os.Getenv("ALPACA_API_KEY"),
		SecretKey:      os.Getenv("ALPACA_SECRET_KEY"),
		Paper:          parseBoolEnv(os.Getenv("ALPACA_PAPER_TRADE"), true),
		TradingBaseURL: strings.TrimRight(ensureScheme(strings.TrimSpace(os.Getenv("TRADING_API_URL"))), "/"),
		DataBaseURL:    MarketDataBaseURL,
		Toolsets:       ParseToolsets(os.Getenv("ALPACA_TOOLSETS")),
		UserAgent:      DefaultUserAgent(),
		ConfirmOrders:  parseBoolEnv(os.Getenv("ALPACA_CONFIRM_ORDERS"), true),
		ConfirmKey:     strings.TrimSpace(os.Getenv("ALPACA_MCP_CONFIRM_KEY")),
	}
	if v := strings.TrimSpace(os.Getenv("DATA_API_URL")); v != "" {
		cfg.DataBaseURL = strings.TrimRight(ensureScheme(v), "/")
	}
	if ua, ok := os.LookupEnv("ALPACA_MCP_USER_AGENT"); ok {
		cfg.UserAgent = strings.TrimSpace(ua)
	}
	return cfg
}

// TradingURL returns the trading API base URL in effect.
func (c Config) TradingURL() string {
	if c.TradingBaseURL != "" {
		return c.TradingBaseURL
	}
	if c.Paper {
		return PaperTradingBaseURL
	}
	return LiveTradingBaseURL
}

// ParseToolsets splits a comma-separated toolset list. An empty value means
// "all toolsets" and returns nil.
func ParseToolsets(raw string) []string { return SplitCSV(raw) }

// SplitCSV splits a comma-separated list, trimming spaces and dropping empty
// items. It returns nil for an empty list.
func SplitCSV(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	for _, t := range strings.Split(raw, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func parseBoolEnv(v string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return def
	case "true", "1", "yes":
		return true
	default:
		return false
	}
}

// ensureScheme prepends https:// when a URL has no scheme, a common .env
// misconfiguration.
func ensureScheme(u string) string {
	if u != "" && !strings.Contains(u, "://") {
		return "https://" + u
	}
	return u
}
