package alpacamcp

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// previewer writes the plain-language summary shown in a confirmation
// prompt. Lookups of prices and positions are best effort: when one fails,
// the summary says the estimate is unavailable and the prompt is still shown.
type previewer struct {
	paper   bool
	trading *apiClient
	data    *apiClient
}

const estimateUnavailable = "Estimate unavailable."

// maxPreviewText bounds any single value copied from the arguments.
const maxPreviewText = 64

// describe is summary marked as paper or live.
func (p *previewer) describe(ctx context.Context, tool string, args map[string]any) string {
	return p.mode() + " " + p.summary(ctx, tool, args)
}

func (p *previewer) mode() string {
	if p.paper {
		return "[PAPER]"
	}
	return "[LIVE ACCOUNT]"
}

func (p *previewer) summary(ctx context.Context, tool string, args map[string]any) string {
	var lines []string
	switch tool {
	case "place_stock_order":
		lines = p.equityOrder(ctx, args, "stock")
	case "place_crypto_order":
		lines = p.equityOrder(ctx, args, "crypto")
	case "place_option_order":
		lines = p.optionOrder(ctx, args)
	case "replace_order_by_id":
		lines = p.replaceOrder(ctx, args)
	case "close_position":
		lines = p.closePosition(ctx, args)
	case "close_all_positions":
		lines = p.closeAll(ctx, args)
	case "exercise_options_position":
		lines = p.exercise(ctx, args)
	case "do_not_exercise_options_position":
		lines = p.doNotExercise(ctx, args)
	case "cancel_all_orders":
		lines = p.cancelAll(ctx)
	case "update_account_config":
		lines = p.accountConfig(ctx, args)
	case "create_locate":
		lines = p.locate(args)
	default:
		lines = []string{"Run " + tool + "."}
	}
	return strings.Join(lines, "\n")
}

// --- orders ---

func (p *previewer) equityOrder(ctx context.Context, args map[string]any, kind string) []string {
	symbol := text(args, "symbol")
	side := text(args, "side")
	qty := text(args, "qty")
	notional := text(args, "notional")
	typ := textDefault(args, "type", "market")
	tif := textDefault(args, "time_in_force", map[string]string{"stock": "day", "crypto": "gtc"}[kind])

	amount := qty + " " + symbol
	if qty == "" && notional != "" {
		amount = price(notional) + " of " + symbol
	}
	lines := []string{fmt.Sprintf("%s %s %s (time in force: %s).", capitalize(side), amount, priceTerms(args, typ), tif)}

	if tp := text(args, "take_profit_limit_price"); tp != "" {
		lines = append(lines, "Take profit at "+price(tp)+".")
	}
	if sl := text(args, "stop_loss_stop_price"); sl != "" {
		line := "Stop loss at " + price(sl)
		if sll := text(args, "stop_loss_limit_price"); sll != "" {
			line += " (limit " + price(sll) + ")"
		}
		lines = append(lines, line+".")
	}
	if b, _ := args["extended_hours"].(bool); b {
		lines = append(lines, "Extended hours allowed.")
	}
	if c := text(args, "order_class"); c != "" && c != "simple" {
		lines = append(lines, "Order class: "+c+".")
	}
	if adv := text(args, "advanced_instructions"); adv != "" {
		lines = append(lines, "Routing instructions: "+adv+".")
	}

	verb := "cost"
	if strings.EqualFold(side, "sell") {
		verb = "proceeds"
	}
	switch {
	case qty == "" && notional != "":
		lines = append(lines, "Amount: "+price(notional)+".")
	case qty != "" && (typ == "limit" || typ == "stop_limit") && text(args, "limit_price") != "":
		lines = append(lines, estimateLine(verb, mul(qty, text(args, "limit_price")), ""))
	case qty != "":
		last, ok := p.latestTrade(ctx, kind, symbol)
		if ok {
			lines = append(lines, estimateLine(verb, mul(qty, last), "last trade "+price(last)))
		} else {
			lines = append(lines, estimateUnavailable)
		}
	}
	return lines
}

func (p *previewer) optionOrder(ctx context.Context, args map[string]any) []string {
	qty := text(args, "qty")
	typ := textDefault(args, "type", "market")
	tif := textDefault(args, "time_in_force", "day")
	legs, _ := args["legs"].([]any)

	if len(legs) > 0 || text(args, "order_class") == "mleg" {
		head := fmt.Sprintf("Multi-leg option order, %s × the strategy, %s (time in force: %s).", qty, typ, tif)
		if lp := text(args, "limit_price"); lp != "" {
			net := "debit"
			if f, ok := parseNum(lp); ok && f < 0 {
				net = "credit"
			}
			head = fmt.Sprintf("Multi-leg option order, %s × the strategy, limit net %s %s (time in force: %s).",
				qty, net, price(strings.TrimPrefix(lp, "-")), tif)
		}
		lines := []string{head}
		for _, l := range legs {
			leg, _ := l.(map[string]any)
			line := fmt.Sprintf("- %s %s × %s", capitalize(text(leg, "side")), text(leg, "ratio_qty"), text(leg, "symbol"))
			if pi := text(leg, "position_intent"); pi != "" {
				line += " (" + pi + ")"
			}
			lines = append(lines, line)
		}
		return lines
	}

	symbol := text(args, "symbol")
	side := text(args, "side")
	line := fmt.Sprintf("%s %s contract(s) of %s %s (time in force: %s).", capitalize(side), qty, symbol, priceTerms(args, typ), tif)
	if pi := text(args, "position_intent"); pi != "" {
		line = strings.TrimSuffix(line, ".") + ", " + pi + "."
	}
	lines := []string{line}
	verb := "cost"
	if strings.EqualFold(side, "sell") {
		verb = "proceeds"
	}
	if lp := text(args, "limit_price"); lp != "" && (typ == "limit" || typ == "stop_limit") {
		lines = append(lines, estimateLine(verb, mul(mul(qty, lp), "100"), qty+" × 100 × "+price(lp)))
	} else if last, ok := p.latestTrade(ctx, "option", symbol); ok {
		lines = append(lines, estimateLine(verb, mul(mul(qty, last), "100"), "last trade "+price(last)+" × 100"))
	} else {
		lines = append(lines, estimateUnavailable)
	}
	return lines
}

// priceTerms describes the order type and its prices.
func priceTerms(args map[string]any, typ string) string {
	limit, stop := text(args, "limit_price"), text(args, "stop_price")
	switch typ {
	case "market":
		return "at market"
	case "limit":
		return "limit at " + price(limit)
	case "stop":
		return "stop at " + price(stop)
	case "stop_limit":
		return "stop at " + price(stop) + ", limit " + price(limit)
	case "trailing_stop":
		if tp := text(args, "trail_percent"); tp != "" {
			return "trailing stop " + tp + "%"
		}
		return "trailing stop " + price(text(args, "trail_price"))
	default:
		return typ + " order"
	}
}

func (p *previewer) replaceOrder(ctx context.Context, args map[string]any) []string {
	id := text(args, "order_id")
	var changes []string
	for _, k := range []string{"qty", "limit_price", "stop_price", "trail", "time_in_force", "client_order_id"} {
		if v := text(args, k); v != "" {
			changes = append(changes, strings.ReplaceAll(k, "_", " ")+" → "+v)
		}
	}
	change := "no changes given"
	if len(changes) > 0 {
		change = strings.Join(changes, ", ")
	}
	order, ok := p.getObject(ctx, p.trading, "/v2/orders/"+url.PathEscape(id), nil)
	if !ok {
		return []string{fmt.Sprintf("Replace order %s: %s.", id, change), "Could not read the current order."}
	}
	current := fmt.Sprintf("%s %s %s %s", capitalize(text(order, "side")), text(order, "qty"), text(order, "symbol"), text(order, "type"))
	if lp := text(order, "limit_price"); lp != "" {
		current += " at " + price(lp)
	}
	return []string{fmt.Sprintf("Replace order %s (%s): %s.", id, current, change)}
}

func (p *previewer) closePosition(ctx context.Context, args map[string]any) []string {
	sym := text(args, "symbol_or_asset_id")
	what := "all of your " + sym + " position"
	if q := text(args, "qty"); q != "" {
		what = q + " of your " + sym + " position"
	} else if pct := text(args, "percentage"); pct != "" {
		what = pct + "% of your " + sym + " position"
	}
	line := "Close " + what + "."
	pos, ok := p.getObject(ctx, p.trading, "/v2/positions/"+url.PathEscape(sym), nil)
	if !ok {
		return []string{line, "Could not read the current position."}
	}
	return []string{line, fmt.Sprintf("You hold %s %s (%s), market value about %s.",
		text(pos, "qty"), text(pos, "symbol"), text(pos, "side"), usd(text(pos, "market_value")))}
}

func (p *previewer) closeAll(ctx context.Context, args map[string]any) []string {
	head := "Close ALL open positions"
	if b, _ := args["cancel_orders"].(bool); b {
		head += " and cancel all open orders first"
	}
	lines := []string{head + "."}
	resp, err := p.trading.do(ctx, http.MethodGet, "/v2/positions", nil, nil, nil)
	if err != nil || resp.Status >= 400 {
		return append(lines, "Could not read the current positions.")
	}
	v, err := decodeJSON(resp.Body)
	list, _ := v.([]any)
	if err != nil {
		return append(lines, "Could not read the current positions.")
	}
	total := 0.0
	var syms []string
	for _, item := range list {
		pos, _ := item.(map[string]any)
		if f, ok := parseNum(text(pos, "market_value")); ok {
			total += math.Abs(f)
		}
		syms = append(syms, text(pos, "symbol"))
	}
	switch {
	case len(list) == 0:
		lines = append(lines, "You have no open positions.")
	default:
		shown := syms
		if len(shown) > 10 {
			shown = append(shown[:10:10], fmt.Sprintf("and %d more", len(syms)-10))
		}
		lines = append(lines, fmt.Sprintf("%d position(s): %s. Total market value about %s.",
			len(list), strings.Join(shown, ", "), usd(strconv.FormatFloat(total, 'f', 2, 64))))
	}
	return lines
}

func (p *previewer) exercise(ctx context.Context, args map[string]any) []string {
	sym := text(args, "symbol_or_contract_id")
	line := "Exercise option contract " + sym + "."
	pos, ok := p.getObject(ctx, p.trading, "/v2/positions/"+url.PathEscape(sym), nil)
	if !ok {
		return []string{line, "Could not read the current position."}
	}
	return []string{line, fmt.Sprintf("You hold %s contract(s) of %s.", text(pos, "qty"), text(pos, "symbol"))}
}

func (p *previewer) doNotExercise(ctx context.Context, args map[string]any) []string {
	sym := text(args, "symbol_or_contract_id")
	lines := []string{
		"Do NOT exercise option contract " + sym + " at expiry.",
		"If it expires in the money it will not be exercised, and its value can be lost.",
	}
	pos, ok := p.getObject(ctx, p.trading, "/v2/positions/"+url.PathEscape(sym), nil)
	if !ok {
		return append(lines, "Could not read the current position.")
	}
	return append(lines, fmt.Sprintf("You hold %s contract(s) of %s.", text(pos, "qty"), text(pos, "symbol")))
}

func (p *previewer) cancelAll(ctx context.Context) []string {
	lines := []string{"Cancel ALL open orders."}
	resp, err := p.trading.do(ctx, http.MethodGet, "/v2/orders", url.Values{"status": {"open"}, "limit": {"500"}}, nil, nil)
	if err != nil || resp.Status >= 400 {
		return append(lines, "Could not read the open orders.")
	}
	v, err := decodeJSON(resp.Body)
	list, ok := v.([]any)
	if err != nil || !ok {
		return append(lines, "Could not read the open orders.")
	}
	if len(list) == 0 {
		return append(lines, "You have no open orders.")
	}
	protective := 0
	syms := map[string]bool{}
	var order []string
	for _, item := range list {
		o, _ := item.(map[string]any)
		switch text(o, "type") {
		case "stop", "stop_limit", "trailing_stop":
			protective++
		}
		if sym := text(o, "symbol"); sym != "" && !syms[sym] {
			syms[sym] = true
			order = append(order, sym)
		}
	}
	if len(order) > 10 {
		order = append(order[:10:10], fmt.Sprintf("and %d more", len(syms)-10))
	}
	lines = append(lines, fmt.Sprintf("%d open order(s), for %s.", len(list), strings.Join(order, ", ")))
	if protective > 0 {
		lines = append(lines, fmt.Sprintf("%d of them are stop or trailing-stop orders; cancelling them removes that protection.", protective))
	}
	return lines
}

func (p *previewer) accountConfig(ctx context.Context, args map[string]any) []string {
	keys := make([]string, 0, len(args))
	for k := range args {
		if args[k] != nil {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	current, ok := p.getObject(ctx, p.trading, "/v2/account/configurations", nil)
	lines := []string{"Change these account settings:"}
	for _, k := range keys {
		to := text(args, k)
		if ok && current[k] != nil {
			from := text(current, k)
			if from == to {
				lines = append(lines, fmt.Sprintf("- %s: stays %s.", k, to))
				continue
			}
			lines = append(lines, fmt.Sprintf("- %s: from %s to %s.", k, from, to))
		} else {
			lines = append(lines, fmt.Sprintf("- %s: set to %s.", k, to))
		}
	}
	if !ok {
		lines = append(lines, "Could not read the current settings.")
	}
	if b, _ := args["suspend_trade"].(bool); b {
		lines = append(lines, "New orders will be blocked until this is turned off.")
	}
	return lines
}

func (p *previewer) locate(args map[string]any) []string {
	qty, sym := text(args, "qty"), text(args, "symbol")
	lines := []string{fmt.Sprintf("Request a locate to borrow %s shares of %s for a short sale.", qty, sym)}
	if lp := text(args, "limit_price"); lp != "" {
		line := "Fee: at most " + price(lp) + " per share"
		if total := mulExact(qty, lp); total != "" {
			line += ", so at most " + price(total) + " in all"
		}
		lines = append(lines, line+".")
	} else {
		lines = append(lines, "Fee: any fee Alpaca quotes is accepted (no limit price).")
	}
	if b, _ := args["all_or_none"].(bool); b {
		lines = append(lines, "All or none: refused unless every share is available.")
	}
	return lines
}

// --- lookups ---

func (p *previewer) getObject(ctx context.Context, c *apiClient, path string, q url.Values) (map[string]any, bool) {
	if c == nil {
		return nil, false
	}
	resp, err := c.do(ctx, http.MethodGet, path, q, nil, nil)
	if err != nil || resp.Status >= 400 {
		return nil, false
	}
	v, err := decodeJSON(resp.Body)
	if err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

// latestTrade returns the last trade price of a stock, crypto pair or option
// contract.
func (p *previewer) latestTrade(ctx context.Context, kind, symbol string) (string, bool) {
	if symbol == "" {
		return "", false
	}
	path := map[string]string{
		"stock":  "/v2/stocks/trades/latest",
		"crypto": "/v1beta3/crypto/us/latest/trades",
		"option": "/v1beta1/options/trades/latest",
	}[kind]
	obj, ok := p.getObject(ctx, p.data, path, url.Values{"symbols": {symbol}})
	if !ok {
		return "", false
	}
	trades, _ := obj["trades"].(map[string]any)
	trade, _ := trades[symbol].(map[string]any)
	price := text(trade, "p")
	if _, ok := parseNum(price); !ok {
		return "", false
	}
	return price, true
}

// --- formatting ---

// text returns an argument or field as a short display string.
func text(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	var s string
	switch v := m[key].(type) {
	case nil:
		return ""
	case string:
		s = v
	case json.Number:
		s = v.String()
	case float64:
		s = strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		s = strconv.FormatBool(v)
	default:
		b, _ := json.Marshal(v)
		s = string(b)
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxPreviewText {
		s = s[:maxPreviewText] + "…"
	}
	return s
}

func textDefault(m map[string]any, key, def string) string {
	if s := text(m, key); s != "" {
		return s
	}
	return def
}

func capitalize(s string) string {
	if s == "" {
		return "?"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func parseNum(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

// mulExact multiplies two plain decimal strings exactly; it returns "" if
// either is not one.
func mulExact(a, b string) string {
	if !plainDecimal.MatchString(a) || !plainDecimal.MatchString(b) {
		return ""
	}
	x, ok1 := new(big.Rat).SetString(a)
	y, ok2 := new(big.Rat).SetString(b)
	if !ok1 || !ok2 {
		return ""
	}
	places := 0
	for _, s := range []string{a, b} {
		if _, frac, ok := strings.Cut(s, "."); ok {
			places += len(frac)
		}
	}
	return new(big.Rat).Mul(x, y).FloatString(places)
}

// mul multiplies two decimal strings; it returns "" if either is not a number.
func mul(a, b string) string {
	x, ok1 := parseNum(a)
	y, ok2 := parseNum(b)
	if !ok1 || !ok2 {
		return ""
	}
	return strconv.FormatFloat(x*y, 'f', -1, 64)
}

func estimateLine(verb, amount, basis string) string {
	if amount == "" {
		return estimateUnavailable
	}
	line := "Estimated " + verb + " about " + usd(amount)
	if basis != "" {
		line += " (" + basis + ")"
	}
	return line + "."
}

// price formats a decimal string as dollars without rounding, for the terms
// of an order: "0.1234" is "$0.1234" and "1000.49" is "$1,000.49". Rounded
// amounts (usd) are only for figures labelled as estimates.
func price(s string) string {
	s = strings.TrimSpace(s)
	if !plainDecimal.MatchString(s) {
		if s == "" {
			return "$?"
		}
		return "$" + s
	}
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign = "-"
	}
	s = strings.TrimLeft(s, "+-")
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	for len(frac) < 2 {
		frac += "0"
	}
	return sign + "$" + thousands(whole) + "." + frac
}

// thousands puts commas between groups of three digits.
func thousands(digits string) string {
	var b strings.Builder
	for i, r := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// usd formats a decimal string as dollars: whole dollars with thousands
// separators from $1,000 up, cents below that.
func usd(s string) string {
	f, ok := parseNum(s)
	if !ok {
		if s == "" {
			return "$?"
		}
		return "$" + s
	}
	neg := f < 0
	f = math.Abs(f)
	var out string
	if f >= 1000 {
		out = "$" + thousands(strconv.FormatFloat(math.Round(f), 'f', 0, 64))
	} else {
		out = "$" + strconv.FormatFloat(f, 'f', 2, 64)
	}
	if neg {
		out = "-" + out
	}
	return out
}
