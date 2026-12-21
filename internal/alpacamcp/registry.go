package alpacamcp

// OutputRisk classifies how much untrusted external text a tool's output may
// contain. It selects the warning text in the trust-boundary envelope.
type OutputRisk string

const (
	// RiskAPIStructured is structured API data such as balances and orders.
	RiskAPIStructured OutputRisk = "api_structured"
	// RiskExternalText is arbitrary third-party prose such as news articles.
	RiskExternalText OutputRisk = "external_text"
)

// ToolDefinition gives a generated tool its MCP name, curated description and
// output risk.
type ToolDefinition struct {
	Name        string
	Description string
	OutputRisk  OutputRisk // empty means RiskAPIStructured
}

// Risk returns the tool's output risk, defaulting to RiskAPIStructured.
func (d ToolDefinition) Risk() OutputRisk {
	if d.OutputRisk == "" {
		return RiskAPIStructured
	}
	return d.OutputRisk
}

// Tools maps OpenAPI operationIds to tool definitions. The names keep the
// upstream v1 naming convention.
var Tools = map[string]ToolDefinition{
	// --- Account ---
	"getAccount": {
		Name:        "get_account_info",
		Description: "Retrieves and formats the current account information including balances and status.",
	},
	"getAccountConfig": {
		Name: "get_account_config",
		Description: "Retrieves the current account configuration settings, including " +
			"trading restrictions, margin settings, PDT checks, and options trading level.",
	},
	"patchAccountConfig": {
		Name: "update_account_config",
		Description: "Updates one or more account configuration settings. Only the fields you " +
			"provide will be changed; all others retain their current values.",
	},
	"getAccountPortfolioHistory": {
		Name:        "get_portfolio_history",
		Description: "Retrieves account portfolio history (equity and P/L) over a requested time window.",
	},
	"getAccountActivities": {
		Name:        "get_account_activities",
		Description: "Returns a list of account activities such as fills, dividends, and transfers.",
	},
	"getAccountActivitiesByActivityType": {
		Name:        "get_account_activities_by_type",
		Description: "Returns account activity entries for a specific type of activity.",
	},

	// --- Trading: Orders ---
	"getAllOrders": {
		Name:        "get_orders",
		Description: "Retrieves and formats orders with the specified filters.",
	},
	"getOrderByOrderID": {
		Name:        "get_order_by_id",
		Description: "Retrieves a single order by its ID.",
	},
	"getOrderByClientOrderId": {
		Name: "get_order_by_client_id",
		Description: "Retrieves a single order specified by the client order ID. " +
			"Note: if the order was replaced, this returns the original order " +
			"(status \"replaced\") with a replaced_by field pointing to the new order ID.",
	},
	"patchOrderByOrderId": {
		Name: "replace_order_by_id",
		Description: "Replaces an existing open order with updated parameters. " +
			"At least one optional field must be provided.",
	},
	"deleteOrderByOrderID": {
		Name:        "cancel_order_by_id",
		Description: "Cancel a specific order by its ID.",
	},
	"deleteAllOrders": {
		Name: "cancel_all_orders",
		Description: "Cancel all open orders. Returns an outcome (accepted, rejected, mixed, unknown or " +
			"nothing_to_do), counts, and one result per order. An accepted cancel can still lose to a fill: " +
			"check get_orders for the final state.",
	},

	// --- Trading: Positions ---
	"getAllOpenPositions": {
		Name:        "get_all_positions",
		Description: "Retrieves all current positions in the portfolio as JSON.",
	},
	"getOpenPosition": {
		Name:        "get_open_position",
		Description: "Retrieves and formats details for a specific open position.",
	},
	"deleteOpenPosition": {
		Name: "close_position",
		Description: "Closes a specific position for a single symbol by placing a sell order. " +
			"If the market is closed, the sell order will remain queued and execute " +
			"at the next market open.",
	},
	"deleteAllOpenPositions": {
		Name: "close_all_positions",
		Description: "Closes all open long and short positions by placing a closing order for each. " +
			"Returns an outcome (accepted, rejected, mixed, unknown or nothing_to_do), counts, and one " +
			"result per position. Accepted means a closing order was accepted, not that the position is " +
			"closed. Never call it again after a mixed or unknown outcome: deal with each position on its " +
			"own. If the market is closed, the closing orders remain queued and execute at the next market open.",
	},
	"optionExercise": {
		Name:        "exercise_options_position",
		Description: "Exercises a held option contract, converting it into the underlying asset.",
	},
	"optionDoNotExercise": {
		Name:        "do_not_exercise_options_position",
		Description: "Submits a do-not-exercise instruction for a held option contract.",
	},

	// --- Watchlists ---
	"getWatchlists": {
		Name:        "get_watchlists",
		Description: "Get all watchlists for the account.",
	},
	"postWatchlist": {
		Name:        "create_watchlist",
		Description: "Creates a new watchlist with specified symbols.",
	},
	"getWatchlistById": {
		Name:        "get_watchlist_by_id",
		Description: "Get a specific watchlist by its ID.",
	},
	"updateWatchlistById": {
		Name: "update_watchlist_by_id",
		Description: "Update an existing watchlist. IMPORTANT: this replaces the entire watchlist. " +
			"You must include the symbols parameter with the full list of desired symbols, " +
			"otherwise all assets will be removed.",
	},
	"deleteWatchlistById": {
		Name:        "delete_watchlist_by_id",
		Description: "Delete a specific watchlist by its ID.",
	},
	"addAssetToWatchlist": {
		Name:        "add_asset_to_watchlist_by_id",
		Description: "Add an asset by symbol to a specific watchlist.",
	},
	"removeAssetFromWatchlist": {
		Name:        "remove_asset_from_watchlist_by_id",
		Description: "Remove an asset by symbol from a specific watchlist.",
	},

	// --- Assets & Market Info ---
	"get-v2-assets": {
		Name: "get_all_assets",
		Description: "Get all available assets with optional filtering. " +
			"WARNING: The unfiltered response is very large (thousands of assets). " +
			"Always narrow results with the status, asset_class, or exchange parameters. " +
			"To look up a single asset, use get_asset instead.",
	},
	"get-v2-assets-symbol_or_asset_id": {
		Name:        "get_asset",
		Description: "Retrieves and formats detailed information about a specific asset.",
	},
	"get-options-contracts": {
		Name:        "get_option_contracts",
		Description: "Retrieves option contracts for underlying symbol(s).",
	},
	"get-option-contract-symbol_or_id": {
		Name:        "get_option_contract",
		Description: "Retrieves a single option contract by symbol or contract ID.",
	},
	"LegacyCalendar": {
		Name: "get_calendar",
		Description: "Retrieves and formats market calendar for specified date range. " +
			"WARNING: Always provide start and end dates (YYYY-MM-DD). " +
			"Without date bounds the response contains the entire multi-year " +
			"calendar and will be extremely large.",
	},
	"LegacyClock": {
		Name:        "get_clock",
		Description: "Retrieves and formats current market status and next open/close times.",
	},
	"get-v2-corporate_actions-announcements": {
		Name: "get_corporate_action_announcements",
		Description: "Retrieves corporate action announcements (dividends, mergers, splits, spinoffs). " +
			"Use a narrow date range and filter by symbol when possible — " +
			"broad queries can return very large responses.",
	},
	"get-v2-corporate_actions-announcements-id": {
		Name:        "get_corporate_action_announcement",
		Description: "Retrieves a single corporate action announcement by ID.",
	},

	// --- Stock Data ---
	"StockBars": {
		Name: "get_stock_bars",
		Description: "Retrieves and formats historical price bars for stocks " +
			"with configurable timeframe and time range.",
	},
	"StockQuotes": {
		Name:        "get_stock_quotes",
		Description: "Retrieves and formats historical quote data (level 1 bid/ask) for stocks.",
	},
	"StockTrades": {
		Name:        "get_stock_trades",
		Description: "Retrieves and formats historical trades for stocks.",
	},
	"StockLatestBars": {
		Name:        "get_stock_latest_bar",
		Description: "Get the latest minute bar for one or more stocks.",
	},
	"StockLatestQuotes": {
		Name:        "get_stock_latest_quote",
		Description: "Retrieves and formats the latest quote for one or more stocks.",
	},
	"StockLatestTrades": {
		Name:        "get_stock_latest_trade",
		Description: "Get the latest trade for one or more stocks.",
	},
	"StockSnapshots": {
		Name: "get_stock_snapshot",
		Description: "Retrieves comprehensive snapshots of stock symbols including latest trade, " +
			"quote, minute bar, daily bar, and previous daily bar.",
	},
	"MostActives": {
		Name:        "get_most_active_stocks",
		Description: "Screens the market for most active stocks by volume or trade count.",
	},
	"Movers": {
		Name:        "get_market_movers",
		Description: "Returns the top market movers (gainers and losers) based on real-time SIP data.",
	},

	// --- Crypto Data ---
	"CryptoBars": {
		Name: "get_crypto_bars",
		Description: "Retrieves and formats historical price bars for cryptocurrencies " +
			"with configurable timeframe and time range.",
	},
	"CryptoQuotes": {
		Name:        "get_crypto_quotes",
		Description: "Returns historical quote data for one or more crypto symbols.",
	},
	"CryptoTrades": {
		Name:        "get_crypto_trades",
		Description: "Returns historical trade data for one or more crypto symbols.",
	},
	"CryptoLatestBars": {
		Name: "get_crypto_latest_bar",
		Description: "Returns the latest minute bar for one or more crypto symbols. " +
			"The loc parameter is required — always set loc to \"us\".",
	},
	"CryptoLatestQuotes": {
		Name: "get_crypto_latest_quote",
		Description: "Returns the latest quote for one or more crypto symbols. " +
			"The loc parameter is required — always set loc to \"us\".",
	},
	"CryptoLatestTrades": {
		Name: "get_crypto_latest_trade",
		Description: "Returns the latest trade for one or more crypto symbols. " +
			"The loc parameter is required — always set loc to \"us\".",
	},
	"CryptoSnapshots": {
		Name: "get_crypto_snapshot",
		Description: "Returns a snapshot for one or more crypto symbols including latest trade, " +
			"quote, minute bar, daily bar, and previous daily bar. " +
			"The loc parameter is required — always set loc to \"us\".",
	},
	"CryptoLatestOrderbooks": {
		Name: "get_crypto_latest_orderbook",
		Description: "Returns the latest orderbook for one or more crypto symbols. " +
			"The loc parameter is required — always set loc to \"us\". " +
			"Note: the response includes the full order book depth and can be large.",
	},

	// --- Options Data ---
	"optionBars": {
		Name:        "get_option_bars",
		Description: "Retrieves historical bar (OHLCV) data for one or more option contracts.",
	},
	"OptionTrades": {
		Name:        "get_option_trades",
		Description: "Retrieves historical trade data for one or more option contracts.",
	},
	"OptionLatestTrades": {
		Name:        "get_option_latest_trade",
		Description: "Retrieves the latest trade for one or more option contracts.",
	},
	"OptionLatestQuotes": {
		Name: "get_option_latest_quote",
		Description: "Retrieves and formats the latest quote for one or more option contracts " +
			"including bid/ask prices, sizes, and exchange information.",
	},
	"OptionSnapshots": {
		Name: "get_option_snapshot",
		Description: "Retrieves comprehensive snapshots of option contracts including latest trade, " +
			"quote, implied volatility, and Greeks.",
	},
	"OptionChain": {
		Name: "get_option_chain",
		Description: "Retrieves option chain data for an underlying symbol, including latest trade, " +
			"quote, implied volatility, and greeks for each contract. " +
			"The response can be very large. Use the type (call/put), " +
			"strike_price_gte/lte, expiration_date, and limit parameters " +
			"to narrow results.",
	},
	"OptionMetaExchanges": {
		Name: "get_option_exchange_codes",
		Description: "Retrieves the mapping of exchange codes to exchange names for option market data. " +
			"Useful for interpreting exchange fields returned by other option data tools.",
	},

	// --- Corporate Actions (Market Data) ---
	"CorporateActions": {
		Name:        "get_corporate_actions",
		Description: "Retrieves and formats corporate action announcements.",
	},

	// --- News ---
	"News": {
		Name: "get_news",
		Description: "Retrieves news articles for stocks and crypto. " +
			"Filter by symbols, date range, and sort order. " +
			"Returns headlines, summaries, URLs, and associated ticker symbols.",
		OutputRisk: RiskExternalText,
	},

	// --- Fixed Income Data ---
	"FixedIncomeLatestQuotes": {
		Name: "get_fixed_income_latest_quotes",
		Description: "Returns the latest quotes for fixed income securities (bonds, treasuries). " +
			"Provide a comma-separated list of ISINs (e.g. 'US912797SX61,US912810SK51'). " +
			"Returns bid/ask prices, sizes, and yield-to-maturity for each security.",
	},

	// --- Locates (Short Selling) ---
	"listLocates": {
		Name: "get_locates",
		Description: "Returns locate requests for the account, filtered by status, symbol, " +
			"or date range. Results are sorted by creation date descending. " +
			"Not available in paper trading.",
	},
	"createLocates": {
		Name: "create_locate",
		Description: "Creates a locate request for a short sale. Requires a symbol and " +
			"quantity. Optionally set a limit price and all-or-none flag. " +
			"Not available in paper trading.",
	},
	"getLocate": {
		Name:        "get_locate",
		Description: "Returns a single locate request by its ID. Not available in paper trading.",
	},
	"listLocateQuotes": {
		Name: "get_locate_quotes",
		Description: "Returns locate availability and pricing for one or more symbols. " +
			"Provide a comma-separated list of symbols. " +
			"Not available in paper trading.",
	},
}

// outputRiskByName returns the output risk of a tool by its MCP name. Unknown
// tools are treated as structured API data.
func outputRiskByName(name string) OutputRisk {
	if readmeDocToolNames[name] {
		return RiskExternalText
	}
	for _, d := range Tools {
		if d.Name == name {
			return d.Risk()
		}
	}
	return RiskAPIStructured
}
