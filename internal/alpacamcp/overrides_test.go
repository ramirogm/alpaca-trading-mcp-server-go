package alpacamcp

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mustCall returns the whole envelope of a tool call.
func mustCall(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res.StructuredContent.(map[string]any)
}

func TestPlaceStockOrderBracketInference(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{})
	call(t, cs, "place_stock_order", map[string]any{
		"symbol": "AAPL", "side": "buy", "qty": 10, "type": "limit", "limit_price": "150",
		"take_profit_limit_price": "170", "stop_loss_stop_price": "140", "stop_loss_limit_price": "139.5",
		"client_order_id": "abc-1",
	})
	r := f.last(t)
	want := map[string]any{
		"symbol": "AAPL", "side": "buy", "qty": "10", "type": "limit", "time_in_force": "day",
		"limit_price": "150", "order_class": "bracket", "client_order_id": "abc-1",
		"take_profit": map[string]any{"limit_price": "170"},
		"stop_loss":   map[string]any{"stop_price": "140", "limit_price": "139.5"},
	}
	if r.Method != "POST" || r.Path != "/v2/orders" || !reflect.DeepEqual(r.Body, want) {
		t.Errorf("got %s %s\n body %v\n want %v", r.Method, r.Path, r.Body, want)
	}
}

func TestPlaceStockOrderDefaultsAndAdvancedInstructions(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{})
	adv := map[string]any{"algorithm": "VWAP", "max_percentage": "0.1"}
	call(t, cs, "place_stock_order", map[string]any{
		"symbol": "SPY", "side": "sell", "notional": "500", "advanced_instructions": adv,
	})
	want := map[string]any{
		"symbol": "SPY", "side": "sell", "notional": "500", "type": "market", "time_in_force": "day",
		"advanced_instructions": adv, "client_order_id": testClientOrderID,
	}
	if b := f.last(t).Body; !reflect.DeepEqual(b, want) {
		t.Errorf("body %v\nwant %v", b, want)
	}
}

func TestPlaceStockOrderValidation(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{})
	data, isErr := call(t, cs, "place_stock_order", map[string]any{
		"symbol": "AAPL", "side": "buy", "qty": "1", "stop_loss_limit_price": "1",
	})
	if !isErr || errorField(data) != "stop_loss_limit_price" {
		t.Errorf("got %v", data)
	}
	data, isErr = call(t, cs, "place_stock_order", map[string]any{"side": "buy", "qty": "1"})
	if !isErr || errorField(data) != "symbol" || !strings.Contains(errorMessage(data), `argument "symbol" is required`) {
		t.Errorf("got %v", data)
	}
	if f.count() != 0 {
		t.Error("invalid orders must not reach the API")
	}
}

func TestPlaceCryptoOrder(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{})
	call(t, cs, "place_crypto_order", map[string]any{"symbol": "BTC/USD", "side": "buy", "notional": 25.5})
	want := map[string]any{"symbol": "BTC/USD", "side": "buy", "notional": "25.5", "type": "market", "time_in_force": "gtc",
		"client_order_id": testClientOrderID}
	if b := f.last(t).Body; !reflect.DeepEqual(b, want) {
		t.Errorf("body %v\nwant %v", b, want)
	}
}

func TestPlaceOptionOrderSendsStopPrice(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{})
	call(t, cs, "place_option_order", map[string]any{
		"symbol": "AAPL250321C00150000", "side": "buy", "qty": "1",
		"type": "stop_limit", "time_in_force": "gtc", "stop_price": "1.25", "limit_price": "1.30",
	})
	b := f.last(t).Body
	if b["stop_price"] != "1.25" || b["type"] != "stop_limit" || b["time_in_force"] != "gtc" {
		t.Errorf("body %v", b)
	}

	call(t, cs, "place_option_order", map[string]any{"symbol": "AAPL250321C00150000", "side": "buy", "qty": "1"})
	if _, ok := f.last(t).Body["stop_price"]; ok {
		t.Error("stop_price should be omitted when unset")
	}
}

func TestPlaceOptionOrderMultiLeg(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{})
	legs := []any{
		map[string]any{"symbol": "AAPL250321C00150000", "ratio_qty": "1", "side": "buy"},
		map[string]any{"symbol": "AAPL250321C00160000", "ratio_qty": 1, "side": "sell"},
	}
	call(t, cs, "place_option_order", map[string]any{"qty": "2", "type": "limit", "limit_price": "1.1", "legs": legs})
	b := f.last(t).Body
	if b["order_class"] != "mleg" || b["qty"] != "2" {
		t.Errorf("body %v", b)
	}
	got, _ := b["legs"].([]any)
	if len(got) != 2 || got[1].(map[string]any)["ratio_qty"] != "1" {
		t.Errorf("legs %v", b["legs"])
	}
	if _, ok := b["symbol"]; ok {
		t.Error("multi-leg parent should not carry a symbol")
	}

	before := f.count()
	data, isErr := call(t, cs, "place_option_order", map[string]any{"qty": "1", "order_class": "mleg"})
	if !isErr || errorField(data) != "legs" {
		t.Errorf("got %v", data)
	}
	data, isErr = call(t, cs, "place_option_order", map[string]any{"qty": "1", "symbol": "X"})
	if !isErr || errorField(data) != "side" {
		t.Errorf("got %v", data)
	}
	if f.count() != before {
		t.Error("invalid orders must not reach the API")
	}
}

func TestOrderRejectedByAPI(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{})
	f.reply(403, `{"message":"insufficient buying power"}`)
	data, isErr := call(t, cs, "place_stock_order", map[string]any{"symbol": "AAPL", "side": "buy", "qty": "1"})
	e, _ := data["error"].(map[string]any)
	if !isErr || e["message"] != "API rejected the order" {
		t.Fatalf("got %v", data)
	}
	if detail, _ := e["detail"].(map[string]any); detail["message"] != "insufficient buying power" {
		t.Errorf("detail = %v", e["detail"])
	}
}

func TestStockBarsRelativeStart(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{})
	call(t, cs, "get_stock_bars", map[string]any{"symbols": "AAPL,MSFT", "timeframe": "1hour", "feed": "iex"})
	r := f.last(t)
	if r.Path != "/v2/stocks/bars" {
		t.Errorf("path %s", r.Path)
	}
	want := map[string]string{
		"symbols": "AAPL,MSFT", "timeframe": "1Hour", "start": "2026-03-05T15:30:00Z",
		"limit": "1000", "adjustment": "raw", "sort": "asc", "feed": "iex",
	}
	for k, v := range want {
		if r.Query.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, r.Query.Get(k), v)
		}
	}
	if _, ok := r.Query["end"]; ok {
		t.Error("end should be omitted")
	}

	// An explicit zero lookback lets the API choose the start.
	call(t, cs, "get_stock_quotes", map[string]any{"symbols": "AAPL", "minutes": 0})
	if _, ok := f.last(t).Query["start"]; ok {
		t.Error("zero lookback should omit start")
	}
	// Explicit start wins over the lookback.
	call(t, cs, "get_stock_trades", map[string]any{"symbols": "AAPL", "start": "2026-01-02T00:00:00Z", "days": 3})
	if s := f.last(t).Query.Get("start"); s != "2026-01-02T00:00:00Z" {
		t.Errorf("start = %s", s)
	}
}

func TestCryptoHistory(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{})
	call(t, cs, "get_crypto_quotes", map[string]any{"symbols": "BTC/USD"})
	r := f.last(t)
	if r.Path != "/v1beta3/crypto/us/quotes" || r.Query.Get("start") != "2026-03-10T15:15:00Z" {
		t.Errorf("got %s ?%v", r.Path, r.Query)
	}
	if _, ok := r.Query["feed"]; ok {
		t.Error("crypto tools take no feed")
	}
	call(t, cs, "get_crypto_bars", map[string]any{"symbols": "BTC/USD", "hours": 6, "days": 0})
	r = f.last(t)
	if r.Query.Get("timeframe") != "1Hour" || r.Query.Get("start") != "2026-03-10T09:30:00Z" {
		t.Errorf("got %v", r.Query)
	}
}

func TestNormalizeTimeframe(t *testing.T) {
	for in, want := range map[string]string{
		"1min": "1Min", "1MIN": "1Min", "2hour": "2Hour", "1Day": "1Day", " 1week ": "1Week",
		"12month": "12Month", "weird": "weird",
	} {
		if got := normalizeTimeframe(in); got != want {
			t.Errorf("normalizeTimeframe(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRelativeStart(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("x", 3600))
	if got := relativeStart(now, 1, 2, 3); got != "2025-12-30T20:57:00Z" {
		t.Errorf("relativeStart = %s", got)
	}
	if got := relativeStart(now, 0, 0, 0); got != "" {
		t.Errorf("zero offset = %q", got)
	}
}

func TestDocsToolsForwardToUpstream(t *testing.T) {
	f := newFakeAlpaca(t)
	docs := &fakeDocs{}
	cs := connect(t, testConfig(f.URL), Options{Docs: docs})
	cases := []struct {
		tool     string
		args     map[string]any
		upstream string
		upArgs   map[string]any
	}{
		{"search_alpaca_docs", map[string]any{"query": "margin"}, "search", map[string]any{"query": "margin"}},
		{"fetch_alpaca_doc", map[string]any{"id": "page-1"}, "fetch", map[string]any{"id": "page-1"}},
		{"list_alpaca_api_endpoints", map[string]any{"title": "Market Data API"}, "list-endpoints", map[string]any{"title": "Market Data API"}},
		{"get_alpaca_endpoint_docs", map[string]any{"path": "/v2/orders", "method": "post"}, "get-endpoint",
			map[string]any{"path": "/v2/orders", "method": "POST", "title": "Trading API"}},
	}
	for _, tc := range cases {
		env := mustCall(t, cs, tc.tool, tc.args)
		if sec := env[SecurityKey].(map[string]any); sec["risk"] != string(RiskExternalText) {
			t.Errorf("%s risk = %v", tc.tool, sec["risk"])
		}
		data := env[DataKey].(map[string]any)
		if data["upstream_tool"] != tc.upstream || !reflect.DeepEqual(data["arguments"], tc.upArgs) {
			t.Errorf("%s forwarded %v", tc.tool, data)
		}
	}
	if len(docs.calls) != len(cases) {
		t.Errorf("got %d upstream calls", len(docs.calls))
	}
}

func TestDocsEndpointSearchIsScopedToAllowedSpecs(t *testing.T) {
	f := newFakeAlpaca(t)
	docs := &fakeDocs{result: &mcp.CallToolResult{StructuredContent: map[string]any{"result": []any{
		map[string]any{"title": "Trading API (reference)", "endpoints": []any{"POST /v2/orders"}},
		map[string]any{"title": "Broker API", "endpoints": []any{"POST /v1/trading/accounts/{id}/orders"}},
		map[string]any{"title": "market data api", "endpoints": []any{}},
	}}}}
	cs := connect(t, testConfig(f.URL), Options{Docs: docs})
	data, isErr := call(t, cs, "search_alpaca_api_specs", map[string]any{"query": "orders"})
	if isErr {
		t.Fatalf("error: %v", data)
	}
	specs, _ := data["specs"].([]any)
	if data["query"] != "orders" || len(specs) != 2 {
		t.Fatalf("got %v", data)
	}
	if specs[0].(map[string]any)["title"] != "Trading API" || specs[1].(map[string]any)["title"] != "Market Data API" {
		t.Errorf("titles not normalized: %v", specs)
	}
	if !reflect.DeepEqual(docs.calls, []docsCall{{"search-endpoints", map[string]any{"pattern": "orders"}}}) {
		t.Errorf("calls %v", docs.calls)
	}
}

func TestDocsRejectBrokerAPI(t *testing.T) {
	f := newFakeAlpaca(t)
	docs := &fakeDocs{}
	cs := connect(t, testConfig(f.URL), Options{Docs: docs})
	for _, tool := range []string{"list_alpaca_api_endpoints", "get_alpaca_endpoint_docs"} {
		data, isErr := call(t, cs, tool, map[string]any{"title": "Broker API", "path": "/v1/x", "method": "GET"})
		want := "Unsupported Alpaca API spec title: Broker API. Use one of: Trading API, Market Data API, Authentication API."
		if !isErr || errorMessage(data) != want {
			t.Errorf("%s: %v", tool, data)
		}
	}
	if len(docs.calls) != 0 {
		t.Errorf("Broker API lookups must not reach upstream: %v", docs.calls)
	}
}

func TestDocsErrorsIncludeFallback(t *testing.T) {
	f := newFakeAlpaca(t)
	cs := connect(t, testConfig(f.URL), Options{Docs: &fakeDocs{err: errors.New("ReadMe timed out")}})
	data, isErr := call(t, cs, "search_alpaca_docs", map[string]any{"query": "x"})
	e, _ := data["error"].(map[string]any)
	if !isErr || e["message"] != "ReadMe MCP error: ReadMe timed out" {
		t.Fatalf("got %v", data)
	}
	fb, _ := e["fallback"].(map[string]any)
	if !reflect.DeepEqual(fb["urls"], []any{
		"https://docs.alpaca.markets/us/reference/api-references",
		"https://docs.alpaca.markets/llms.txt",
		"https://alpaca.markets/llms-full.txt",
	}) {
		t.Errorf("fallback %v", fb)
	}

	cs = connect(t, testConfig(f.URL), Options{Docs: &fakeDocs{result: &mcp.CallToolResult{
		IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "boom"}},
	}}})
	data, isErr = call(t, cs, "fetch_alpaca_doc", map[string]any{"id": "x"})
	if e, _ := data["error"].(map[string]any); !isErr || e["message"] != "ReadMe MCP error" || e["detail"] == nil {
		t.Errorf("upstream isError: %v", data)
	}
}

func TestNormalizeToolResult(t *testing.T) {
	text := func(s string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
	}
	if got := normalizeToolResult(text(`{"a":1}`)); got["a"] == nil {
		t.Errorf("json object: %v", got)
	}
	if got := normalizeToolResult(text(`[1,2]`)); got["result"] == nil {
		t.Errorf("json array: %v", got)
	}
	got := normalizeToolResult(text("plain words"))
	if blocks, _ := got["content"].([]any); len(blocks) != 1 {
		t.Errorf("plain text: %v", got)
	}
}
