package alpacamcp

import (
	"errors"
	"fmt"
	"net/url"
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
//
// A yes/no setting that is neither true nor false is an error, so that a typo
// such as "ture" cannot select live trading or turn confirmation off.
func ConfigFromEnv() (Config, error) {
	paper, err := parseBoolEnv("ALPACA_PAPER_TRADE", true)
	if err != nil {
		return Config{}, err
	}
	confirm, err := parseBoolEnv("ALPACA_CONFIRM_ORDERS", true)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		APIKey:         os.Getenv("ALPACA_API_KEY"),
		SecretKey:      os.Getenv("ALPACA_SECRET_KEY"),
		Paper:          paper,
		TradingBaseURL: strings.TrimRight(ensureScheme(strings.TrimSpace(os.Getenv("TRADING_API_URL"))), "/"),
		DataBaseURL:    MarketDataBaseURL,
		Toolsets:       ParseToolsets(os.Getenv("ALPACA_TOOLSETS")),
		UserAgent:      DefaultUserAgent(),
		ConfirmOrders:  confirm,
		ConfirmKey:     strings.TrimSpace(os.Getenv("ALPACA_MCP_CONFIRM_KEY")),
	}
	if v := strings.TrimSpace(os.Getenv("DATA_API_URL")); v != "" {
		cfg.DataBaseURL = strings.TrimRight(ensureScheme(v), "/")
	}
	if ua, ok := os.LookupEnv("ALPACA_MCP_USER_AGENT"); ok {
		cfg.UserAgent = strings.TrimSpace(ua)
	}
	return cfg, cfg.Validate()
}

// Validate checks that the settings agree with each other. NewServer calls
// it too.
func (c Config) Validate() error {
	switch c.TradingEndpoint() {
	case EndpointPaper:
		if !c.Paper {
			return errors.New("TRADING_API_URL is Alpaca's paper API but ALPACA_PAPER_TRADE=false; " +
				"remove TRADING_API_URL or set ALPACA_PAPER_TRADE=true")
		}
	case EndpointLive:
		if c.Paper {
			return errors.New("TRADING_API_URL is Alpaca's live API but ALPACA_PAPER_TRADE is true; " +
				"remove TRADING_API_URL, or set ALPACA_PAPER_TRADE=false to trade with real money")
		}
	case EndpointInvalid:
		return errors.New("TRADING_API_URL must be an http(s) URL with a host")
	}
	return nil
}

// Kinds of trading endpoint.
const (
	EndpointPaper   = "paper"
	EndpointLive    = "live"
	EndpointCustom  = "custom" // a proxy or a test server
	EndpointInvalid = "invalid"
)

// TradingEndpoint says which kind of trading endpoint TradingURL is. For a
// custom one, the paper or live label shown to people comes from Paper alone.
func (c Config) TradingEndpoint() string {
	u, err := url.Parse(c.TradingURL())
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return EndpointInvalid
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	switch host {
	case "paper-api.alpaca.markets":
		return EndpointPaper
	case "api.alpaca.markets":
		return EndpointLive
	}
	return EndpointCustom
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

// parseBoolEnv reads a yes/no environment variable. Empty or unset means
// def; anything other than the spellings below is an error naming it.
func parseBoolEnv(name string, def bool) (bool, error) {
	v := strings.TrimSpace(os.Getenv(name))
	switch strings.ToLower(v) {
	case "":
		return def, nil
	case "true", "1", "yes", "on":
		return true, nil
	case "false", "0", "no", "off":
		return false, nil
	}
	return false, fmt.Errorf("%s=%q: want true or false (also accepted: 1/0, yes/no, on/off)", name, v)
}

// ensureScheme prepends https:// when a URL has no scheme, a common .env
// misconfiguration.
func ensureScheme(u string) string {
	if u != "" && !strings.Contains(u, "://") {
		return "https://" + u
	}
	return u
}
