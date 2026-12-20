package alpacamcp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// routes is a fake Alpaca API that answers by path and records the queries.
type routes struct {
	mu      sync.Mutex
	queries map[string][]string
}

func newRoutes(t *testing.T, answer func(r *http.Request) (int, string)) (*routes, string) {
	t.Helper()
	rs := &routes{queries: map[string][]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs.mu.Lock()
		rs.queries[r.URL.Path] = append(rs.queries[r.URL.Path], r.URL.RawQuery)
		rs.mu.Unlock()
		if r.Method != http.MethodGet {
			t.Errorf("a view tool sent %s %s", r.Method, r.URL.Path)
		}
		status, body := answer(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return rs, srv.URL
}

func TestAppViewsAreServed(t *testing.T) {
	cs := connect(t, testConfig("http://127.0.0.1:9"), Options{})
	tools := listTools(t, cs)
	for name, uri := range map[string]string{"show_portfolio": portfolioAppURI, "show_option_chain": optionChainAppURI} {
		tool := tools[name]
		if tool == nil {
			t.Fatalf("%s is missing", name)
		}
		if want := map[string]any{"resourceUri": uri}; !reflect.DeepEqual(tool.Meta["ui"], want) {
			t.Errorf("%s _meta.ui = %v, want %v", name, tool.Meta["ui"], want)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not marked read-only", name)
		}
		res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
		if err != nil || len(res.Contents) != 1 {
			t.Fatalf("reading %s: %v", uri, err)
		}
		c := res.Contents[0]
		if c.MIMEType != "text/html;profile=mcp-app" || c.URI != uri {
			t.Errorf("%s served as %q at %q", uri, c.MIMEType, c.URI)
		}
		if !strings.HasPrefix(c.Text, "<!DOCTYPE html>") || strings.Contains(c.Text, "{{") || !strings.Contains(c.Text, "ui/initialize") {
			t.Errorf("%s is not a complete document", uri)
		}
		// The sandbox blocks external files, and API text must not become markup.
		if m := regexp.MustCompile(`\ssrc=|<link|@import|fetch\(|innerHTML|insertAdjacentHTML|document\.write`).FindString(c.Text); m != "" {
			t.Errorf("%s contains %q", uri, m)
		}
		// A view only ever asks for tools that change nothing.
		called := regexp.MustCompile(`host\.call\("([a-z_]+)"`).FindAllStringSubmatch(c.Text, -1)
		if len(called) == 0 {
			t.Errorf("%s calls no tools", uri)
		}
		for _, m := range called {
			if tool := tools[m[1]]; tool == nil || !tool.Annotations.ReadOnlyHint {
				t.Errorf("%s calls %s, which is missing or not read-only", uri, m[1])
			}
		}
	}
}

func TestAppToolsFollowToolsets(t *testing.T) {
	for toolsets, want := range map[string][2]bool{
		"account,trading":     {true, false},
		"account":             {false, false},
		"options-data,assets": {false, true},
		"options-data":        {false, false},
	} {
		cfg := testConfig("http://127.0.0.1:9")
		cfg.Toolsets = strings.Split(toolsets, ",")
		tools := listTools(t, connect(t, cfg, Options{}))
		if got := [2]bool{tools["show_portfolio"] != nil, tools["show_option_chain"] != nil}; got != want {
			t.Errorf("toolsets %s: portfolio, chain = %v, want %v", toolsets, got, want)
		}
	}
}

func TestShowPortfolio(t *testing.T) {
	fail := false
	_, url := newRoutes(t, func(r *http.Request) (int, string) {
		switch {
		case r.URL.Path == "/v2/account":
			return 200, `{"id":"secret-id","account_number":"PA123","equity":"10150.25","last_equity":"10000","cash":"500","buying_power":"1000"}`
		case fail:
			return 403, `{"message":"forbidden."}`
		default:
			return 200, `[{"symbol":"AAPL","asset_id":"x","side":"long","qty":"5","market_value":"950.5","unrealized_pl":"-12.5"}]`
		}
	})
	cs := connect(t, testConfig(url), Options{})
	data, isErr := call(t, cs, "show_portfolio", nil)
	want := map[string]any{
		"account_mode": "paper",
		"account":      map[string]any{"equity": "10150.25", "last_equity": "10000", "cash": "500", "buying_power": "1000", "day_change": "150.25"},
		"positions":    []any{map[string]any{"symbol": "AAPL", "side": "long", "qty": "5", "market_value": "950.5", "unrealized_pl": "-12.5"}},
	}
	if isErr || !reflect.DeepEqual(data, want) {
		t.Errorf("got %v\nwant %v", data, want)
	}
	// Half a portfolio must not look like a whole one.
	fail = true
	if data, isErr := call(t, cs, "show_portfolio", nil); !isErr || errorMessage(data) != "Alpaca API error" {
		t.Errorf("failed positions request: %v", data)
	}
}

func TestShowOptionChain(t *testing.T) {
	price := `{"trades":{"AAPL":{"p":190.12}}}`
	rs, url := newRoutes(t, func(r *http.Request) (int, string) {
		switch r.URL.Path {
		case "/v2/stocks/trades/latest":
			return 200, price
		case "/v2/options/contracts":
			if r.URL.Query().Get("page_token") == "" {
				return 200, `{"option_contracts":[{"expiration_date":"2026-03-20"},{"expiration_date":"2026-03-13"},{"expiration_date":"2026-03-13"}],"next_page_token":"p2"}`
			}
			return 200, `{"option_contracts":[{"expiration_date":"2026-06-19"}],"next_page_token":null}`
		case "/v1beta1/options/snapshots/AAPL":
			var b []string
			for _, strike := range []string{"150", "170", "175", "180", "185", "190", "195", "200", "205", "210", "215", "230"} {
				for _, k := range []string{"C", "P"} {
					b = append(b, `"AAPL260320`+k+`00`+strike+`000":{"latestQuote":{"bp":1.1,"ap":1.2},"greeks":{"delta":0.5},"impliedVolatility":0.3,"dailyBar":{"v":7}}`)
				}
			}
			return 200, `{"snapshots":{` + strings.Join(b, ",") + `,"garbage":{}}}`
		}
		return 404, `{}`
	})
	cs := connect(t, testConfig(url), Options{}) // the clock says 2026-03-10

	data, isErr := call(t, cs, "show_option_chain", map[string]any{"underlying_symbol": " aapl "})
	if isErr {
		t.Fatalf("failed: %v", data)
	}
	if want := []any{"2026-03-13", "2026-03-20", "2026-06-19"}; !reflect.DeepEqual(data["expirations"], want) {
		t.Errorf("expirations = %v, want %v", data["expirations"], want)
	}
	if data["expiration_date"] != "2026-03-20" || data["underlying_price"] != "190.12" || data["underlying_symbol"] != "AAPL" {
		t.Errorf("got %v", data)
	}
	near := data["contracts_near_price"].([]any)
	first, last := near[0].(map[string]any), near[len(near)-1].(map[string]any)
	if len(near) != 20 || fmt.Sprint(first["strike"]) != "170" || first["type"] != "call" || fmt.Sprint(last["strike"]) != "215" || last["type"] != "put" {
		t.Errorf("%d contracts from %v to %v, want the 5 strikes on each side", len(near), first, last)
	}
	if got, want := fmt.Sprint(first), "map[ask:1.2 bid:1.1 delta:0.5 implied_volatility:0.3 strike:170 symbol:AAPL260320C00170000 type:call volume:7]"; got != want {
		t.Errorf("first contract = %s\nwant %s", got, want)
	}
	if q := rs.queries["/v2/options/contracts"][0]; !strings.Contains(q, "expiration_date_lte=2030-") || !strings.Contains(q, "strike_price_gte=161.60") {
		t.Errorf("expiration search = %s", q)
	}

	for _, tc := range []struct{ symbol, date, want string }{
		{"AAPL/../x", "", "must be a ticker"},
		{"AAPL", "next friday", "YYYY-MM-DD"},
		{"AAPL", "2026-03-21", "No options of AAPL expire on 2026-03-21"},
		{"", "", "underlying_symbol"},
	} {
		data, isErr := call(t, cs, "show_option_chain", map[string]any{"underlying_symbol": tc.symbol, "expiration_date": tc.date})
		if !isErr || !strings.Contains(errorMessage(data), tc.want) {
			t.Errorf("%q %q: got %v, want an error with %q", tc.symbol, tc.date, data, tc.want)
		}
	}

	// Without a price the view still works; the model is told why it has no rows.
	price = `{"trades":{}}`
	data, isErr = call(t, cs, "show_option_chain", map[string]any{"underlying_symbol": "AAPL"})
	if isErr || data["note"] == nil || data["contracts_near_price"] != nil || len(data["expirations"].([]any)) != 3 {
		t.Errorf("without a price: %v", data)
	}
}
