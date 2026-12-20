package alpacamcp

import (
	"context"
	"embed"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP Apps (https://modelcontextprotocol.io/extensions/apps/overview): HTML
// views that a supporting client shows in a sandboxed frame next to a tool's
// result. Each view belongs to one tool here. The tool returns a short result
// that is useful on its own, for the model and for clients without MCP Apps;
// the view loads anything bulky itself by calling the server's read-only tools
// through the client, so it does not pass through the model.
//
// The views only display data. They call no tool that changes anything, and
// any call they make goes through the same sign-in and approval checks as the
// model's.

const (
	appMIMEType = "text/html;profile=mcp-app"

	portfolioAppURI   = "ui://alpaca/portfolio.html"
	optionChainAppURI = "ui://alpaca/option-chain.html"
)

//go:embed apps
var appFiles embed.FS

// appHTML returns a view as one self-contained document: the sandbox's default
// policy allows inline code only, and no network access.
func appHTML(name string) string {
	read := func(file string) string {
		b, err := appFiles.ReadFile("apps/" + file)
		if err != nil {
			panic(err) // embedded, so only a typo here can cause it
		}
		return string(b)
	}
	return strings.NewReplacer(
		"/*{{shared.css}}*/", read("shared.css"),
		"/*{{shared.js}}*/", read("shared.js"),
	).Replace(read(name))
}

// addAppTool registers a read-only tool and the view that displays it.
func addAppTool(s *mcp.Server, uri, file string, tool *mcp.Tool, fn toolFunc) {
	tool.Meta = mcp.Meta{"ui": map[string]any{"resourceUri": uri}}
	addTool(s, tool, fn)

	html := appHTML(file)
	s.AddResource(&mcp.Resource{
		URI: uri, Name: tool.Name, Title: tool.Annotations.Title,
		Description: "Interactive view for " + tool.Name + ".",
		MIMEType:    appMIMEType,
	}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
			URI: uri, MIMEType: appMIMEType, Text: html,
			Meta: mcp.Meta{"ui": map[string]any{"prefersBorder": true}},
		}}}, nil
	})
}

// registerAppTools adds the tools whose views can work with the active
// toolsets.
func registerAppTools(s *mcp.Server, active map[string]bool, p *previewer, now func() time.Time) {
	if active["account"] && active["trading"] {
		addAppTool(s, portfolioAppURI, "portfolio.html", &mcp.Tool{
			Name: "show_portfolio",
			Description: "Shows the person their portfolio: account value over time, buying power and open positions with " +
				"profit and loss. Use it when they want to see or review their portfolio. Clients that support MCP Apps " +
				"display it as an interactive view; the result holds the same balances and positions as data.",
			Annotations: readOnlyAnnotations("Portfolio"),
			InputSchema: objectSchema(nil, schema{}),
		}, p.portfolio)
	}
	if active["options-data"] && active["assets"] {
		addAppTool(s, optionChainAppURI, "option-chain.html", &mcp.Tool{
			Name: "show_option_chain",
			Description: "Shows the person the option chain of a stock or ETF, to explore by expiration and strike and to filter by " +
				"delta, spread and volume. Use it when they want to see or compare options. Clients that support MCP Apps " +
				"display it as an interactive view. The result lists the expirations and only the contracts near the current " +
				"price; use get_option_chain when you need others yourself.",
			Annotations: readOnlyAnnotations("Option Chain"),
			InputSchema: objectSchema([]string{"underlying_symbol"}, schema{
				"underlying_symbol": stringProp(`Ticker of the underlying stock or ETF (e.g. "AAPL").`),
				"expiration_date": stringProp("Expiration to open first (YYYY-MM-DD). " +
					"Omit for the first one at least a week away."),
			}),
		}, func(ctx context.Context, args map[string]any) (any, bool) { return p.optionChain(ctx, args, now()) })
	}
}

// fetch performs a GET and returns the decoded body, or an error payload.
func fetch(ctx context.Context, c *apiClient, path string, q url.Values) (value any, errPayload map[string]any) {
	resp, err := c.do(ctx, http.MethodGet, path, q, nil, nil)
	if err != nil {
		if isTimeout(err) {
			return nil, errorPayload("Request timed out. Try again.", "timeout", true)
		}
		return nil, errorPayload("HTTP transport error: " + err.Error())
	}
	if resp.Status >= 400 {
		return nil, apiErrorPayload("Alpaca API error", resp)
	}
	v, err := decodeJSON(resp.Body)
	if err != nil {
		return nil, errorPayload("Alpaca sent a response that is not JSON")
	}
	return v, nil
}

// pick copies the named fields that are present.
func pick(m map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			out[k] = v
		}
	}
	return out
}

func (p *previewer) accountMode() string {
	if p.paper {
		return "paper"
	}
	return "live"
}

func (p *previewer) portfolio(ctx context.Context, _ map[string]any) (any, bool) {
	v, e := fetch(ctx, p.trading, "/v2/account", nil)
	if e != nil {
		return e, true
	}
	acct, _ := v.(map[string]any)
	v, e = fetch(ctx, p.trading, "/v2/positions", nil)
	if e != nil {
		return e, true
	}
	list, _ := v.([]any)
	positions := make([]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			positions = append(positions, pick(m, "symbol", "asset_class", "side", "qty", "avg_entry_price",
				"current_price", "market_value", "cost_basis", "unrealized_pl", "unrealized_plpc",
				"unrealized_intraday_pl", "unrealized_intraday_plpc"))
		}
	}
	account := pick(acct, "currency", "status", "equity", "last_equity", "cash", "buying_power",
		"options_buying_power", "long_market_value", "short_market_value")
	if now, ok := parseNum(text(acct, "equity")); ok {
		if before, ok := parseNum(text(acct, "last_equity")); ok {
			account["day_change"] = strconv.FormatFloat(now-before, 'f', 2, 64)
		}
	}
	return map[string]any{"account_mode": p.accountMode(), "account": account, "positions": positions}, false
}

var (
	underlyingPattern = regexp.MustCompile(`^[A-Z][A-Z0-9.]{0,9}$`)
	// occPattern is an option contract symbol: root, YYMMDD, C or P, and the
	// strike in thousandths.
	occPattern = regexp.MustCompile(`^[A-Z0-9.]{1,6}\d{6}([CP])(\d{8})$`)
)

const (
	// nearStrikes is how many strikes on each side of the price the model gets.
	nearStrikes = 5
	// maxContractPages bounds the search for expirations (10,000 contracts a page).
	maxContractPages = 5
)

func (p *previewer) optionChain(ctx context.Context, args map[string]any, now time.Time) (any, bool) {
	r := &argReader{args: args}
	symbol := strings.ToUpper(strings.TrimSpace(r.requiredStr("underlying_symbol")))
	wanted := strings.TrimSpace(r.str("expiration_date"))
	if r.err != nil {
		return errorPayload(r.err.Error()), true
	}
	if !underlyingPattern.MatchString(symbol) {
		return errorPayload("underlying_symbol must be a ticker such as AAPL"), true
	}
	if _, err := time.Parse(time.DateOnly, wanted); wanted != "" && err != nil {
		return errorPayload("expiration_date must be a date as YYYY-MM-DD"), true
	}

	// Near the price every expiration has strikes, so looking only there
	// finds them all without listing the whole chain.
	price, strikes := "", url.Values{}
	if s, ok := p.latestTrade(ctx, "stock", symbol); ok {
		if f, ok := parseNum(s); ok && f > 0 {
			price = s
			reach := math.Max(f*0.15, 5)
			strikes.Set("strike_price_gte", strconv.FormatFloat(math.Max(f-reach, 0), 'f', 2, 64))
			strikes.Set("strike_price_lte", strconv.FormatFloat(f+reach, 'f', 2, 64))
		}
	}
	// Options expire on New York dates. Standard time is close enough here.
	today := now.UTC().Add(-5 * time.Hour)
	expirations, e := p.expirations(ctx, symbol, strikes, today)
	if e == nil && len(expirations) == 0 && len(strikes) > 0 {
		expirations, e = p.expirations(ctx, symbol, nil, today)
	}
	if e != nil {
		return e, true
	}
	if len(expirations) == 0 {
		return errorPayload("No listed options found for " + symbol + "."), true
	}

	selected := wanted
	if selected == "" {
		selected = expirations[len(expirations)-1]
		for _, d := range expirations {
			if d >= today.AddDate(0, 0, 7).Format(time.DateOnly) {
				selected = d
				break
			}
		}
	} else if i := sort.SearchStrings(expirations, wanted); i == len(expirations) || expirations[i] != wanted {
		return errorPayload("No options of "+symbol+" expire on "+wanted+".", "expirations", expirations), true
	}

	out := map[string]any{
		"underlying_symbol": symbol, "expirations": expirations, "expiration_date": selected,
	}
	if price == "" {
		out["note"] = "The current price is not available, so no contracts are listed here. Use get_option_chain for them."
		return out, false
	}
	out["underlying_price"] = price
	strikes.Set("expiration_date", selected)
	strikes.Set("limit", "1000")
	v, e := fetch(ctx, p.data, "/v1beta1/options/snapshots/"+url.PathEscape(symbol), strikes)
	if e != nil {
		return e, true
	}
	chain, _ := v.(map[string]any)
	snapshots, _ := chain["snapshots"].(map[string]any)
	f, _ := parseNum(price)
	out["contracts_near_price"] = nearestContracts(snapshots, f)
	return out, false
}

// expirations lists the dates on which calls of symbol expire, in order.
func (p *previewer) expirations(ctx context.Context, symbol string, strikes url.Values, today time.Time) ([]string, map[string]any) {
	q := url.Values{
		"underlying_symbols":  {symbol},
		"type":                {"call"},
		"expiration_date_gte": {today.Format(time.DateOnly)},
		// The API stops at next weekend unless told otherwise.
		"expiration_date_lte": {today.AddDate(4, 0, 0).Format(time.DateOnly)},
		"limit":               {"10000"},
	}
	for k, v := range strikes {
		q[k] = v
	}
	seen := map[string]bool{}
	for range maxContractPages {
		v, e := fetch(ctx, p.trading, "/v2/options/contracts", q)
		if e != nil {
			return nil, e
		}
		page, _ := v.(map[string]any)
		contracts, _ := page["option_contracts"].([]any)
		for _, c := range contracts {
			m, _ := c.(map[string]any)
			if d := text(m, "expiration_date"); d != "" {
				seen[d] = true
			}
		}
		token := text(page, "next_page_token")
		if token == "" {
			break
		}
		q.Set("page_token", token)
	}
	dates := make([]string, 0, len(seen))
	for d := range seen {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	return dates, nil
}

// nearestContracts returns the contracts at the strikes closest to price,
// ordered by strike, with the figures that matter when comparing them.
func nearestContracts(snapshots map[string]any, price float64) []any {
	type contract struct {
		symbol, kind string
		strike       float64
	}
	var all []contract
	strikes := map[float64]bool{}
	for sym := range snapshots {
		m := occPattern.FindStringSubmatch(sym)
		if m == nil {
			continue
		}
		n, _ := strconv.ParseFloat(m[2], 64)
		kind := "call"
		if m[1] == "P" {
			kind = "put"
		}
		all = append(all, contract{sym, kind, n / 1000})
		strikes[n/1000] = true
	}
	var below, above []float64
	for k := range strikes {
		if k <= price {
			below = append(below, k)
		} else {
			above = append(above, k)
		}
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(below)))
	sort.Float64s(above)
	near := map[float64]bool{}
	for _, side := range [][]float64{below, above} {
		for i := 0; i < len(side) && i < nearStrikes; i++ {
			near[side[i]] = true
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].strike != all[j].strike {
			return all[i].strike < all[j].strike
		}
		return all[i].kind < all[j].kind
	})
	out := []any{}
	for _, c := range all {
		if !near[c.strike] {
			continue
		}
		snap, _ := snapshots[c.symbol].(map[string]any)
		row := map[string]any{"symbol": c.symbol, "type": c.kind, "strike": c.strike}
		for name, at := range map[string][2]string{
			"bid": {"latestQuote", "bp"}, "ask": {"latestQuote", "ap"}, "last": {"latestTrade", "p"},
			"volume": {"dailyBar", "v"}, "delta": {"greeks", "delta"},
		} {
			if group, _ := snap[at[0]].(map[string]any); group[at[1]] != nil {
				row[name] = group[at[1]]
			}
		}
		if iv := snap["impliedVolatility"]; iv != nil {
			row["implied_volatility"] = iv
		}
		out = append(out, row)
	}
	return out
}
