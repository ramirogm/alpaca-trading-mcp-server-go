package alpacamcp

import "sort"

// Spec names for the two bundled OpenAPI documents.
const (
	SpecTrading    = "trading"
	SpecMarketData = "market-data"
)

// Toolset groups OpenAPI operations that are exposed together.
type Toolset struct {
	Spec       string
	Operations []string
}

// Toolsets maps toolset names (as used in ALPACA_TOOLSETS) to the OpenAPI
// operationIds they expose. Only endpoints listed here become MCP tools; new
// endpoints in the specs are excluded until they are added here and to Tools
// in registry.go.
var Toolsets = map[string]Toolset{
	"account": {Spec: SpecTrading, Operations: []string{
		"getAccount",
		"getAccountConfig",
		"patchAccountConfig",
		"getAccountPortfolioHistory",
		"getAccountActivities",
		"getAccountActivitiesByActivityType",
	}},
	"trading": {Spec: SpecTrading, Operations: []string{
		"getAllOrders",
		"getOrderByOrderID",
		"getOrderByClientOrderId",
		"patchOrderByOrderId",
		"deleteOrderByOrderID",
		"deleteAllOrders",
		// postOrder is excluded: it is replaced by place_stock_order,
		// place_crypto_order and place_option_order (orders.go).
		"getAllOpenPositions",
		"getOpenPosition",
		"deleteOpenPosition",
		"deleteAllOpenPositions",
		"optionExercise",
		"optionDoNotExercise",
	}},
	"watchlists": {Spec: SpecTrading, Operations: []string{
		"getWatchlists",
		"postWatchlist",
		"getWatchlistById",
		"updateWatchlistById",
		"deleteWatchlistById",
		"addAssetToWatchlist",
		"removeAssetFromWatchlist",
	}},
	"assets": {Spec: SpecTrading, Operations: []string{
		"get-v2-assets",
		"get-v2-assets-symbol_or_asset_id",
		"get-options-contracts",
		"get-option-contract-symbol_or_id",
		"LegacyCalendar",
		"LegacyClock",
		"get-v2-corporate_actions-announcements",
		"get-v2-corporate_actions-announcements-id",
	}},
	"stock-data": {Spec: SpecMarketData, Operations: []string{
		"StockBars",
		"StockQuotes",
		"StockTrades",
		"StockLatestBars",
		"StockLatestQuotes",
		"StockLatestTrades",
		"StockSnapshots",
		"MostActives",
		"Movers",
	}},
	"crypto-data": {Spec: SpecMarketData, Operations: []string{
		"CryptoBars",
		"CryptoQuotes",
		"CryptoTrades",
		"CryptoLatestBars",
		"CryptoLatestQuotes",
		"CryptoLatestTrades",
		"CryptoSnapshots",
		"CryptoLatestOrderbooks",
	}},
	"options-data": {Spec: SpecMarketData, Operations: []string{
		"optionBars",
		"OptionTrades",
		"OptionLatestTrades",
		"OptionLatestQuotes",
		"OptionSnapshots",
		"OptionChain",
		"OptionMetaExchanges",
	}},
	"corporate-actions": {Spec: SpecMarketData, Operations: []string{
		"CorporateActions",
	}},
	"news": {Spec: SpecMarketData, Operations: []string{
		"News",
	}},
	"fixed-income-data": {Spec: SpecMarketData, Operations: []string{
		"FixedIncomeLatestQuotes",
	}},
	"locates": {Spec: SpecTrading, Operations: []string{
		"listLocates",
		"createLocates",
		"getLocate",
		"listLocateQuotes",
	}},
}

// OverrideOperationIDs are operations served by hand-written tools instead of
// generated ones. They are never generated even when their toolset is active.
var OverrideOperationIDs = map[string]bool{
	"postOrder":    true,
	"StockBars":    true,
	"StockQuotes":  true,
	"StockTrades":  true,
	"CryptoBars":   true,
	"CryptoQuotes": true,
	"CryptoTrades": true,
}

// ToolsetNames returns the known toolset names, sorted.
func ToolsetNames() []string {
	names := make([]string, 0, len(Toolsets))
	for n := range Toolsets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// activeToolsets resolves the requested toolsets (nil = all) to a set, and
// returns any requested names that are unknown.
func activeToolsets(requested []string) (active map[string]bool, unknown []string) {
	active = map[string]bool{}
	if requested == nil {
		for n := range Toolsets {
			active[n] = true
		}
		return active, nil
	}
	for _, n := range requested {
		if _, ok := Toolsets[n]; ok {
			active[n] = true
		} else {
			unknown = append(unknown, n)
		}
	}
	return active, unknown
}

// ActiveOperations returns the allowed operationIds grouped by spec name for
// the given active toolsets.
func ActiveOperations(active map[string]bool) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for name, ts := range Toolsets {
		if !active[name] {
			continue
		}
		if out[ts.Spec] == nil {
			out[ts.Spec] = map[string]bool{}
		}
		for _, op := range ts.Operations {
			out[ts.Spec][op] = true
		}
	}
	return out
}
