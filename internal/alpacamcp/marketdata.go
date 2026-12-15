package alpacamcp

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The raw historical market data endpoints require absolute RFC 3339 start
// times. These tools add relative lookback parameters (days, hours, minutes)
// and compute the start time themselves: models are unreliable at turning
// "the last 5 days" into a timestamp.

var timeframeAliases = map[string]string{
	"1min": "1Min", "5min": "5Min", "15min": "15Min", "30min": "30Min",
	"1hour": "1Hour", "4hour": "4Hour",
	"1day": "1Day", "1week": "1Week", "1month": "1Month",
}

var timeframePattern = regexp.MustCompile(`^(\d+)(min|hour|day|week|month)$`)

// normalizeTimeframe maps case variants such as "2hour" to the API's "2Hour".
func normalizeTimeframe(tf string) string {
	lower := strings.ToLower(strings.TrimSpace(tf))
	if alias, ok := timeframeAliases[lower]; ok {
		return alias
	}
	if m := timeframePattern.FindStringSubmatch(lower); m != nil {
		return m[1] + strings.ToUpper(m[2][:1]) + m[2][1:]
	}
	return tf
}

// relativeStart returns now minus the offset as an RFC 3339 UTC timestamp,
// or "" when the offset is zero so the API applies its own default.
func relativeStart(now time.Time, days, hours, minutes int) string {
	if days == 0 && hours == 0 && minutes == 0 {
		return ""
	}
	d := time.Duration(days)*24*time.Hour + time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute
	return now.UTC().Add(-d).Format("2006-01-02T15:04:05Z")
}

// marketDataGet performs a GET and turns the response into a tool payload.
func marketDataGet(ctx context.Context, c *apiClient, path string, params [][2]string) (any, bool) {
	q := url.Values{}
	for _, p := range params {
		if p[1] != "" {
			q.Set(p[0], p[1])
		}
	}
	resp, err := c.do(ctx, http.MethodGet, path, q, nil, nil)
	if err != nil {
		if isTimeout(err) {
			return errorPayload("Request timed out. Try narrowing the time range or reducing the limit.", "timeout", true), true
		}
		return errorPayload("HTTP transport error: " + err.Error()), true
	}
	if resp.Status >= 400 {
		return apiErrorPayload("Market data API error", resp), true
	}
	return successPayload(resp), false
}

func readOnlyAnnotations(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: ptr(false),
		IdempotentHint:  true,
		OpenWorldHint:   ptr(true),
	}
}

// historyTool describes one historical market data tool.
type historyTool struct {
	name, title, description, path string
	symbolsDesc                    string
	timeframe                      string // default timeframe; "" if the endpoint has none
	days, hours, minutes           int    // default lookback
	stock                          bool   // stock endpoints take feed, currency, asof (and adjustment for bars)
}

const (
	stockSymbolsDesc  = `Comma-separated tickers (e.g. "AAPL" or "AAPL,MSFT,GOOG").`
	cryptoSymbolsDesc = `Comma-separated crypto pairs (e.g. "BTC/USD" or "BTC/USD,ETH/USD").`
)

var stockHistoryTools = []historyTool{
	{
		name: "get_stock_bars", title: "Get Stock Bars", path: "/v2/stocks/bars",
		description: "Retrieve historical price bars (OHLCV) for one or more stocks. " +
			"When start is omitted, it is automatically computed as now minus the days/hours/minutes lookback.",
		symbolsDesc: stockSymbolsDesc, timeframe: "1Day", days: 5, stock: true,
	},
	{
		name: "get_stock_quotes", title: "Get Stock Quotes", path: "/v2/stocks/quotes",
		description: "Retrieve historical bid/ask quotes (level 1) for one or more stocks. " +
			"When start is omitted, it is automatically computed as now minus the days/hours/minutes lookback.",
		symbolsDesc: stockSymbolsDesc, minutes: 20, stock: true,
	},
	{
		name: "get_stock_trades", title: "Get Stock Trades", path: "/v2/stocks/trades",
		description: "Retrieve historical trade data for one or more stocks. " +
			"When start is omitted, it is automatically computed as now minus the days/hours/minutes lookback.",
		symbolsDesc: stockSymbolsDesc, minutes: 20, stock: true,
	},
}

var cryptoHistoryTools = []historyTool{
	{
		name: "get_crypto_bars", title: "Get Crypto Bars", path: "/v1beta3/crypto/us/bars",
		description: "Retrieve historical price bars (OHLCV) for one or more cryptocurrencies. " +
			"When start is omitted, it is automatically computed as now minus the days/hours/minutes lookback.",
		symbolsDesc: cryptoSymbolsDesc, timeframe: "1Hour", days: 1,
	},
	{
		name: "get_crypto_quotes", title: "Get Crypto Quotes", path: "/v1beta3/crypto/us/quotes",
		description: "Retrieve historical bid/ask quotes for one or more cryptocurrencies. " +
			"When start is omitted, it is automatically computed as now minus the days/hours/minutes lookback.",
		symbolsDesc: cryptoSymbolsDesc, minutes: 15,
	},
	{
		name: "get_crypto_trades", title: "Get Crypto Trades", path: "/v1beta3/crypto/us/trades",
		description: "Retrieve historical trade data for one or more cryptocurrencies. " +
			"When start is omitted, it is automatically computed as now minus the days/hours/minutes lookback.",
		symbolsDesc: cryptoSymbolsDesc, minutes: 15,
	},
}

func (h historyTool) inputSchema() schema {
	props := schema{
		"symbols": stringProp(h.symbolsDesc),
		"start":   stringProp("Inclusive start time (RFC 3339). Omit to use relative lookback."),
		"end":     stringProp("Inclusive end time (RFC 3339). Omit for current time."),
		"days":    intPropDefault("Days to look back when start is omitted (default "+strconv.Itoa(h.days)+").", h.days),
		"hours":   intPropDefault("Additional hours in the lookback (default "+strconv.Itoa(h.hours)+").", h.hours),
		"minutes": intPropDefault("Additional minutes in the lookback (default "+strconv.Itoa(h.minutes)+").", h.minutes),
		"limit":   intPropDefault("Max total data points returned across all symbols, 1–10000 (default 1000).", 1000),
		"sort":    stringPropDefault(`Timestamp sort order — "asc" (default) or "desc".`, "asc"),
	}
	if h.timeframe != "" {
		props["timeframe"] = stringPropDefault(`Bar aggregation period — "1Min", "5Min", "15Min", "30Min", `+
			`"1Hour", "1Day", "1Week", or "1Month".`, h.timeframe)
	}
	if h.stock {
		props["feed"] = stringProp(`Data feed — "sip" (all US exchanges, default, paid), "iex" (IEX only, free tier), ` +
			`"otc", or "boats". Paper/free accounts must set feed="iex" to avoid 403 errors.`)
		props["currency"] = stringProp(`Price currency (ISO 4217, e.g. "USD"). Default USD.`)
		props["asof"] = stringProp("As-of date (YYYY-MM-DD) for point-in-time symbol mapping. " +
			"Useful for backtesting with historical ticker changes.")
		if h.timeframe != "" {
			props["adjustment"] = stringPropDefault(`Price adjustment — "raw", "split", "dividend", "spin-off", or "all". `+
				`Comma-separated combos allowed (e.g. "split,dividend"). Default "raw".`, "raw")
		}
	}
	return objectSchema([]string{"symbols"}, props)
}

func (h historyTool) handler(c *apiClient, now func() time.Time) toolFunc {
	return func(ctx context.Context, args map[string]any) (any, bool) {
		r := &argReader{args: args}
		symbols := r.requiredStr("symbols")
		start := r.str("start")
		days := r.intDefault("days", h.days)
		hours := r.intDefault("hours", h.hours)
		minutes := r.intDefault("minutes", h.minutes)
		params := [][2]string{
			{"symbols", symbols},
			{"end", r.str("end")},
			{"limit", strconv.Itoa(r.intDefault("limit", 1000))},
			{"sort", r.strDefault("sort", "asc")},
		}
		if h.timeframe != "" {
			params = append(params, [2]string{"timeframe", normalizeTimeframe(r.strDefault("timeframe", h.timeframe))})
		}
		if h.stock {
			params = append(params,
				[2]string{"feed", r.str("feed")},
				[2]string{"currency", r.str("currency")},
				[2]string{"asof", r.str("asof")},
			)
			if h.timeframe != "" {
				params = append(params, [2]string{"adjustment", r.strDefault("adjustment", "raw")})
			}
		}
		if r.err != nil {
			return errorPayload(r.err.Error()), true
		}
		if start == "" {
			start = relativeStart(now(), days, hours, minutes)
		}
		params = append(params, [2]string{"start", start})
		return marketDataGet(ctx, c, h.path, params)
	}
}

func registerHistoryTools(s *mcp.Server, c *apiClient, tools []historyTool, now func() time.Time) {
	for _, h := range tools {
		addTool(s, &mcp.Tool{
			Name:        h.name,
			Description: h.description,
			Annotations: readOnlyAnnotations(h.title),
			InputSchema: h.inputSchema(),
		}, h.handler(c, now))
	}
}
