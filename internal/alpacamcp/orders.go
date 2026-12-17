package alpacamcp

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// POST /v2/orders has many parameters covering stocks, crypto, options,
// bracket orders, trailing stops and multi-leg orders. It is split into three
// focused tools with curated parameters per asset class.

const clientOrderIDDesc = "Unique idempotency key. If the request times out, you can safely retry " +
	"with the same value — the API will reject duplicates. Recommended for every order."

func orderAnnotations(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: ptr(true),
		IdempotentHint:  false,
		OpenWorldHint:   ptr(true),
	}
}

// postOrder submits an order. A timeout is reported explicitly, because the
// request may have reached Alpaca even though no response arrived: a blind
// retry could place a duplicate order.
func postOrder(ctx context.Context, c *apiClient, body map[string]any) (any, bool) {
	resp, err := c.do(ctx, http.MethodPost, "/v2/orders", nil, body, nil)
	if err != nil {
		if isTimeout(err) {
			return errorPayload("Request was sent but timed out waiting for a response. "+
				"The order MAY have been placed. Check open orders before "+
				"retrying. If you set client_order_id, you can safely retry "+
				"with the same value — the API will reject the duplicate.", "timeout", true), true
		}
		return errorPayload("HTTP transport error: " + err.Error() + ". " +
			"The order may or may not have reached Alpaca: check open orders before retrying."), true
	}
	if resp.Status >= 400 {
		return apiErrorPayload("API rejected the order", resp), true
	}
	return successPayload(resp), false
}

func setIf(body map[string]any, key, val string) {
	if val != "" {
		body[key] = val
	}
}

func registerOrderTools(s *mcp.Server, c *apiClient, gate *confirmGate) {
	addGatedTool(s, &mcp.Tool{
		Name:        "place_stock_order",
		Description: "Place a stock or ETF order.",
		Annotations: orderAnnotations("Place Stock Order"),
		InputSchema: objectSchema([]string{"symbol", "side"}, schema{
			"symbol":   stringProp(`Stock ticker (e.g., "AAPL", "SPY").`),
			"side":     stringProp(`"buy" or "sell".`),
			"qty":      decimalProp("Number of shares. Mutually exclusive with notional."),
			"notional": decimalProp(`Dollar amount to trade. Mutually exclusive with qty. Only valid for market orders with time_in_force="day".`),
			"type":     stringPropDefault(`Order type — "market", "limit", "stop", "stop_limit", "trailing_stop".`, "market"),
			"time_in_force": stringPropDefault(
				`"day", "gtc", "opg", "cls", "ioc", or "fok".`, "day"),
			"limit_price":   decimalProp("Required for limit and stop_limit orders."),
			"stop_price":    decimalProp("Required for stop and stop_limit orders."),
			"trail_price":   decimalProp("Dollar trail amount for trailing_stop orders."),
			"trail_percent": decimalProp("Percent trail for trailing_stop orders."),
			"extended_hours": boolPropDefault("Allow execution in pre-market, after-hours, and overnight sessions. "+
				`Only works with type="limit" and time_in_force="day" or "gtc".`, false),
			"client_order_id": stringProp(clientOrderIDDesc),
			"order_class": stringProp(`"simple", "bracket", "oco", or "oto". Automatically set to "bracket" ` +
				"when take_profit or stop_loss params are provided."),
			"take_profit_limit_price": decimalProp("Limit price for bracket take-profit leg."),
			"stop_loss_stop_price":    decimalProp("Stop price for bracket stop-loss leg."),
			"stop_loss_limit_price":   decimalProp("Limit price for bracket stop-loss leg."),
			"advanced_instructions": schema{
				"type": "object",
				"description": "Alpaca Elite Smart Router routing/algo payload. Stocks-only (options and crypto " +
					"reject it). Requires the account to be on Elite Smart Router routing; non-Elite accounts " +
					"will see the field ignored or rejected. Shapes: " +
					`DMA Gateway: {"algorithm": "DMA", "destination": "NYSE"|"NASDAQ"|"ARCA", "display_qty": "<round lot, optional>"} ` +
					`— only with type="limit"|"market" and time_in_force="day"; not compatible with opg/cls/gtc or stop orders. ` +
					`VWAP: {"algorithm": "VWAP", "start_time": "<RFC3339, optional>", "end_time": "<RFC3339, optional>", "max_percentage": "<0<x<1, optional>"} ` +
					`— does not participate in open/close auctions. ` +
					`TWAP: {"algorithm": "TWAP", "start_time": "<RFC3339, optional>", "end_time": "<RFC3339, optional>", "max_percentage": "<0<x<1, optional>"} ` +
					"— does not participate in open/close auctions.",
			},
		}),
	}, func(ctx context.Context, args map[string]any) (any, bool) {
		r := &argReader{args: args}
		body := map[string]any{
			"symbol":        r.requiredStr("symbol"),
			"side":          r.requiredStr("side"),
			"type":          r.strDefault("type", "market"),
			"time_in_force": r.strDefault("time_in_force", "day"),
		}
		setIf(body, "qty", r.decimal("qty"))
		setIf(body, "notional", r.decimal("notional"))
		setIf(body, "limit_price", r.decimal("limit_price"))
		setIf(body, "stop_price", r.decimal("stop_price"))
		setIf(body, "trail_price", r.decimal("trail_price"))
		setIf(body, "trail_percent", r.decimal("trail_percent"))
		if r.boolean("extended_hours") {
			body["extended_hours"] = true
		}
		setIf(body, "client_order_id", r.str("client_order_id"))
		orderClass := r.str("order_class")
		tp := r.decimal("take_profit_limit_price")
		slStop := r.decimal("stop_loss_stop_price")
		slLimit := r.decimal("stop_loss_limit_price")
		adv := r.object("advanced_instructions")
		if r.err != nil {
			return errorPayload(r.err.Error()), true
		}
		if slLimit != "" && slStop == "" {
			return errorPayload("stop_loss_limit_price requires stop_loss_stop_price"), true
		}
		if (tp != "" || slStop != "") && orderClass == "" {
			orderClass = "bracket"
		}
		setIf(body, "order_class", orderClass)
		if tp != "" {
			body["take_profit"] = map[string]any{"limit_price": tp}
		}
		if slStop != "" {
			sl := map[string]any{"stop_price": slStop}
			setIf(sl, "limit_price", slLimit)
			body["stop_loss"] = sl
		}
		if adv != nil {
			body["advanced_instructions"] = adv
		}
		return postOrder(ctx, c, body)
	}, gate)

	addGatedTool(s, &mcp.Tool{
		Name:        "place_crypto_order",
		Description: "Place a cryptocurrency order.",
		Annotations: orderAnnotations("Place Crypto Order"),
		InputSchema: objectSchema([]string{"symbol", "side"}, schema{
			"symbol":   stringProp(`Crypto pair (e.g., "BTC/USD", "ETH/USD").`),
			"side":     stringProp(`"buy" or "sell".`),
			"qty":      decimalProp("Number of coins/tokens. Mutually exclusive with notional."),
			"notional": decimalProp("Dollar amount to trade. Mutually exclusive with qty. Only valid for market orders."),
			"type":     stringPropDefault(`"market", "limit", or "stop_limit".`, "market"),
			"time_in_force": stringPropDefault(
				`"gtc" (default) or "ioc". Crypto does not support "day" or "fok".`, "gtc"),
			"limit_price":     decimalProp("Required for limit and stop_limit orders."),
			"stop_price":      decimalProp("Required for stop_limit orders."),
			"client_order_id": stringProp(clientOrderIDDesc),
		}),
	}, func(ctx context.Context, args map[string]any) (any, bool) {
		r := &argReader{args: args}
		body := map[string]any{
			"symbol":        r.requiredStr("symbol"),
			"side":          r.requiredStr("side"),
			"type":          r.strDefault("type", "market"),
			"time_in_force": r.strDefault("time_in_force", "gtc"),
		}
		setIf(body, "qty", r.decimal("qty"))
		setIf(body, "notional", r.decimal("notional"))
		setIf(body, "limit_price", r.decimal("limit_price"))
		setIf(body, "stop_price", r.decimal("stop_price"))
		setIf(body, "client_order_id", r.str("client_order_id"))
		if r.err != nil {
			return errorPayload(r.err.Error()), true
		}
		return postOrder(ctx, c, body)
	}, gate)

	addGatedTool(s, &mcp.Tool{
		Name: "place_option_order",
		Description: "Place an options order (single-leg or multi-leg). " +
			"For single-leg orders, provide symbol, side, and qty. " +
			`For multi-leg orders, provide qty, legs, and optionally order_class="mleg" (auto-inferred). ` +
			"Symbol and side on the parent are not needed for multi-leg.",
		Annotations: orderAnnotations("Place Option Order"),
		InputSchema: objectSchema([]string{"qty"}, schema{
			"qty": decimalProp("Number of contracts. Required for both single-leg and multi-leg orders. " +
				"For multi-leg, this is the strategy multiplier — each leg's ratio_qty is scaled by this " +
				`value (e.g., qty="10" with ratio_qty="2" = 20 contracts for that leg).`),
			"type": stringPropDefault(`"market", "limit", "stop", or "stop_limit" for single-leg. `+
				`Multi-leg supports only "market" and "limit".`, "market"),
			"time_in_force": stringPropDefault(`"day" or "gtc".`, "day"),
			"symbol":        stringProp(`OCC option symbol (e.g., "AAPL250321C00150000"). Required for single-leg.`),
			"side":          stringProp(`"buy" or "sell". Required for single-leg.`),
			"position_intent": stringProp(`"buy_to_open", "buy_to_close", "sell_to_open", or "sell_to_close". ` +
				"Clarifies whether the trade opens or closes a position. Optional but recommended."),
			"limit_price": decimalProp("Required for limit and stop_limit orders. For multi-leg, this is the net " +
				"debit/credit (positive = debit/cost, negative = credit/proceeds)."),
			"stop_price":      decimalProp("Required for stop and stop_limit orders. Single-leg only."),
			"client_order_id": stringProp(clientOrderIDDesc),
			"order_class":     stringProp(`Set to "mleg" for multi-leg orders. Automatically inferred when legs are provided.`),
			"legs": schema{
				"type":        "array",
				"description": "Legs for multi-leg orders (max 4).",
				"maxItems":    4,
				"items": objectSchema([]string{"symbol", "ratio_qty"}, schema{
					"symbol":          stringProp("OCC option symbol of the leg."),
					"ratio_qty":       decimalProp("Ratio quantity of the leg, as a string."),
					"side":            stringProp(`"buy" or "sell".`),
					"position_intent": stringProp(`"buy_to_open", "buy_to_close", "sell_to_open", or "sell_to_close".`),
				}),
			},
		}),
	}, func(ctx context.Context, args map[string]any) (any, bool) {
		r := &argReader{args: args}
		qty := r.decimal("qty")
		symbol := r.str("symbol")
		side := r.str("side")
		orderClass := r.str("order_class")
		legs := r.objectList("legs")
		hasLegs := r.present("legs")
		body := map[string]any{
			"type":          r.strDefault("type", "market"),
			"time_in_force": r.strDefault("time_in_force", "day"),
		}
		setIf(body, "position_intent", r.str("position_intent"))
		setIf(body, "limit_price", r.decimal("limit_price"))
		setIf(body, "stop_price", r.decimal("stop_price"))
		setIf(body, "client_order_id", r.str("client_order_id"))
		if r.err != nil {
			return errorPayload(r.err.Error()), true
		}
		if qty == "" {
			return errorPayload(`argument "qty" is required`), true
		}
		body["qty"] = qty

		isMultiLeg := hasLegs || orderClass == "mleg"
		if isMultiLeg && !hasLegs {
			return errorPayload("Multi-leg orders require the legs parameter"), true
		}
		if !isMultiLeg && (symbol == "" || side == "") {
			return errorPayload("Single-leg orders require symbol and side"), true
		}
		if hasLegs && orderClass == "" {
			orderClass = "mleg"
		}
		setIf(body, "symbol", symbol)
		setIf(body, "side", side)
		setIf(body, "order_class", orderClass)
		if hasLegs {
			out := make([]map[string]any, len(legs))
			for i, leg := range legs {
				out[i] = leg
				if _, isNum := leg["ratio_qty"].(float64); isNum {
					// Alpaca expects ratio_qty as a string.
					out[i] = cloneWith(leg, "ratio_qty", (&argReader{args: leg}).decimal("ratio_qty"))
				}
			}
			body["legs"] = out
		}
		return postOrder(ctx, c, body)
	}, gate)
}

func cloneWith(m map[string]any, key string, val any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	out[key] = val
	return out
}
