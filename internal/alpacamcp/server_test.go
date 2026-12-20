package alpacamcp

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

var expectedTools = []string{
	// Account
	"get_account_info", "get_account_config", "update_account_config", "get_portfolio_history",
	"get_account_activities", "get_account_activities_by_type",
	// Trading: orders
	"get_orders", "get_order_by_id", "get_order_by_client_id", "replace_order_by_id",
	"cancel_order_by_id", "cancel_all_orders",
	// Trading: positions
	"get_all_positions", "get_open_position", "close_position", "close_all_positions",
	"exercise_options_position", "do_not_exercise_options_position",
	// Watchlists
	"get_watchlists", "create_watchlist", "get_watchlist_by_id", "update_watchlist_by_id",
	"delete_watchlist_by_id", "add_asset_to_watchlist_by_id", "remove_asset_from_watchlist_by_id",
	// Assets & market info
	"get_all_assets", "get_asset", "get_option_contracts", "get_option_contract", "get_calendar",
	"get_clock", "get_corporate_action_announcements", "get_corporate_action_announcement",
	// Stock data
	"get_stock_bars", "get_stock_quotes", "get_stock_trades", "get_stock_latest_bar",
	"get_stock_latest_quote", "get_stock_latest_trade", "get_stock_snapshot",
	"get_most_active_stocks", "get_market_movers",
	// Crypto data
	"get_crypto_bars", "get_crypto_quotes", "get_crypto_trades", "get_crypto_latest_bar",
	"get_crypto_latest_quote", "get_crypto_latest_trade", "get_crypto_snapshot",
	"get_crypto_latest_orderbook",
	// Options data
	"get_option_bars", "get_option_trades", "get_option_latest_trade", "get_option_latest_quote",
	"get_option_snapshot", "get_option_chain", "get_option_exchange_codes",
	// Corporate actions, news, fixed income
	"get_corporate_actions", "get_news", "get_fixed_income_latest_quotes",
	// Locates
	"get_locates", "create_locate", "get_locate", "get_locate_quotes",
	// Order overrides
	"place_stock_order", "place_crypto_order", "place_option_order",
	// Docs
	"search_alpaca_docs", "fetch_alpaca_doc", "search_alpaca_api_specs",
	"list_alpaca_api_endpoints", "get_alpaca_endpoint_docs",
}

func TestToolSetMatchesUpstream(t *testing.T) {
	f := newFakeAlpaca(t)
	tools := listTools(t, connect(t, testConfig(f.URL), Options{}))
	// The two tools with a view exist only in this port.
	for _, name := range []string{"show_portfolio", "show_option_chain"} {
		if tools[name] == nil {
			t.Errorf("%s is missing", name)
		}
		delete(tools, name)
	}
	if len(tools) != 72 {
		t.Errorf("got %d tools, want 72", len(tools))
	}
	var got []string
	for name := range tools {
		got = append(got, name)
	}
	want := append([]string(nil), expectedTools...)
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tool names differ\n got %v\nwant %v", got, want)
	}
	for name, tool := range tools {
		if strings.TrimSpace(tool.Description) == "" {
			t.Errorf("%s has no description", name)
		}
		if tool.Annotations == nil {
			t.Errorf("%s has no annotations", name)
		}
		s, _ := tool.InputSchema.(map[string]any)
		if s["type"] != "object" {
			t.Errorf("%s: input schema type is %v", name, s["type"])
		}
	}
}

func TestOrderToolsAreDestructive(t *testing.T) {
	f := newFakeAlpaca(t)
	tools := listTools(t, connect(t, testConfig(f.URL), Options{}))
	for _, name := range []string{"place_stock_order", "place_crypto_order", "place_option_order"} {
		a := tools[name].Annotations
		if a == nil || a.DestructiveHint == nil || !*a.DestructiveHint || a.ReadOnlyHint {
			t.Errorf("%s: want destructiveHint=true, readOnlyHint=false; got %+v", name, a)
		}
	}
}

func TestReadOnlyAnnotations(t *testing.T) {
	f := newFakeAlpaca(t)
	tools := listTools(t, connect(t, testConfig(f.URL), Options{}))
	for name := range readmeDocToolNames {
		a := tools[name].Annotations
		if a == nil || !a.ReadOnlyHint || a.OpenWorldHint == nil || !*a.OpenWorldHint ||
			a.DestructiveHint == nil || *a.DestructiveHint {
			t.Errorf("%s: want readOnly, openWorld, non-destructive; got %+v", name, a)
		}
	}
	if a := tools["get_account_info"].Annotations; !a.ReadOnlyHint {
		t.Errorf("get_account_info (GET) should be read-only")
	}
	if a := tools["cancel_all_orders"].Annotations; a.ReadOnlyHint || !*a.DestructiveHint {
		t.Errorf("cancel_all_orders (DELETE) should be destructive")
	}
}

func TestToolsetFiltering(t *testing.T) {
	f := newFakeAlpaca(t)
	cfg := testConfig(f.URL)
	cfg.Toolsets = []string{"account", "no-such-toolset"}
	tools := listTools(t, connect(t, cfg, Options{}))
	if _, ok := tools["get_account_info"]; !ok {
		t.Error("account toolset should expose get_account_info")
	}
	for _, name := range []string{"place_stock_order", "get_stock_bars", "get_orders", "get_crypto_bars"} {
		if _, ok := tools[name]; ok {
			t.Errorf("%s should not be exposed with ALPACA_TOOLSETS=account", name)
		}
	}
	for name := range readmeDocToolNames {
		if _, ok := tools[name]; !ok {
			t.Errorf("docs tool %s should always be registered", name)
		}
	}
	if len(tools) != 6+len(readmeDocToolNames) {
		t.Errorf("got %d tools, want %d", len(tools), 6+len(readmeDocToolNames))
	}
}

func TestStockDataToolsetOnlyAddsStockHistory(t *testing.T) {
	f := newFakeAlpaca(t)
	cfg := testConfig(f.URL)
	cfg.Toolsets = []string{"stock-data"}
	tools := listTools(t, connect(t, cfg, Options{}))
	if _, ok := tools["get_stock_bars"]; !ok {
		t.Error("stock-data should expose get_stock_bars")
	}
	if _, ok := tools["get_crypto_bars"]; ok {
		t.Error("stock-data should not expose get_crypto_bars")
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("ALPACA_API_KEY", "k")
	t.Setenv("ALPACA_SECRET_KEY", "s")
	t.Setenv("ALPACA_PAPER_TRADE", "False")
	t.Setenv("ALPACA_TOOLSETS", " account, trading ,")
	t.Setenv("DATA_API_URL", "data.example.com/")
	t.Setenv("TRADING_API_URL", "")
	t.Setenv("ALPACA_MCP_USER_AGENT", "custom-client/1.0")
	cfg := ConfigFromEnv()
	if cfg.Paper || cfg.TradingURL() != LiveTradingBaseURL {
		t.Errorf("paper=%v url=%s, want live", cfg.Paper, cfg.TradingURL())
	}
	if !reflect.DeepEqual(cfg.Toolsets, []string{"account", "trading"}) {
		t.Errorf("toolsets = %v", cfg.Toolsets)
	}
	if cfg.DataBaseURL != "https://data.example.com" {
		t.Errorf("data url = %s", cfg.DataBaseURL)
	}
	if cfg.UserAgent != "custom-client/1.0" {
		t.Errorf("user agent = %q", cfg.UserAgent)
	}

	t.Setenv("ALPACA_PAPER_TRADE", "")
	t.Setenv("ALPACA_MCP_USER_AGENT", " ")
	cfg = ConfigFromEnv()
	if !cfg.Paper || cfg.TradingURL() != PaperTradingBaseURL {
		t.Error("paper trading should be the default")
	}
	if cfg.UserAgent != "" {
		t.Errorf("blank ALPACA_MCP_USER_AGENT should opt out, got %q", cfg.UserAgent)
	}
}

func TestUserAgentHeader(t *testing.T) {
	for _, tc := range []struct {
		name, ua, want string
		sent           bool
	}{
		{"default", DefaultUserAgent(), DefaultUserAgent(), true},
		{"custom", "custom-client/1.0", "custom-client/1.0", true},
		{"opt-out", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAlpaca(t)
			cfg := testConfig(f.URL)
			cfg.UserAgent = tc.ua
			call(t, connect(t, cfg, Options{}), "get_clock", nil)
			h := f.last(t).Header
			if _, sent := h["User-Agent"]; sent != tc.sent || h.Get("User-Agent") != tc.want {
				t.Errorf("User-Agent = %q (sent=%v), want %q (sent=%v)", h.Get("User-Agent"), sent, tc.want, tc.sent)
			}
			if h.Get("APCA-API-KEY-ID") != "test-key" || h.Get("APCA-API-SECRET-KEY") != "test-secret" {
				t.Error("auth headers missing")
			}
		})
	}
	if !strings.HasPrefix(DefaultUserAgent(), "APCA-MCP-TRADING/") {
		t.Errorf("default user agent %q lost the APCA-MCP-TRADING prefix", DefaultUserAgent())
	}
}
