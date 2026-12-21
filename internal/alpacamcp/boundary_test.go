package alpacamcp

import (
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests pin down the single-process boundary the README states (One
// server process). If shared, atomic consumption of confirmations is ever
// added, TestSharedKeyIsNotSharedState must change with the README.

var fixedKey = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

// Two processes with the same key each accept a confirmation once: the key is
// shared, the record of which confirmations were used is not. A restart with
// a fixed key is the same as a second process.
func TestSharedKeyIsNotSharedState(t *testing.T) {
	fake := newRoutedAlpaca(t, aaplTrade)
	cfg := confirmConfig(fake.URL)
	cfg.ConfirmKey = fixedKey
	a := rawClient(t, cfg, Options{})
	b := rawClient(t, cfg, Options{})

	first := rawCall(t, a, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500})
	if first.RequestState == "" {
		t.Fatalf("no confirmation asked: %+v", first)
	}
	confirmed := &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500,
		InputResponses: acceptResponses(), RequestState: first.RequestState}
	if res := rawCall(t, a, confirmed); res.IsError || res.NeedsInput() {
		t.Fatalf("confirmed call on the first process: %+v", res)
	}
	if res := rawCall(t, a, confirmed); !res.NeedsInput() {
		t.Errorf("the first process accepted the same confirmation twice: %+v", res)
	}
	if res := rawCall(t, b, confirmed); res.IsError || res.NeedsInput() {
		t.Errorf("expected the documented limit (another process accepts it once more), got %+v", res)
	}
	if n := len(fake.writes()); n != 2 {
		t.Errorf("writes = %d, want 2: one per process", n)
	}
}

// Without a fixed key each process makes its own, so a confirmation from one
// process, or from before a restart, is refused by another.
func TestRandomKeyIsPerProcess(t *testing.T) {
	fake := newRoutedAlpaca(t, aaplTrade)
	cfg := confirmConfig(fake.URL)
	a := rawClient(t, cfg, Options{})
	b := rawClient(t, cfg, Options{})
	first := rawCall(t, a, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500})
	res := rawCall(t, b, &mcp.CallToolParams{Name: "place_stock_order", Arguments: buy500,
		InputResponses: acceptResponses(), RequestState: first.RequestState})
	if !res.NeedsInput() || len(fake.writes()) != 0 {
		t.Errorf("another process accepted the confirmation: %+v", res)
	}
}

func TestFixedConfirmKeyWarns(t *testing.T) {
	logs := &lockedBuffer{}
	cfg := confirmConfig("http://127.0.0.1:1")
	cfg.ConfirmKey = fixedKey
	if _, err := NewServer(cfg, Options{Docs: &fakeDocs{}, Logger: slog.New(slog.NewTextHandler(logs, nil))}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "ALPACA_MCP_CONFIRM_KEY is set") || !strings.Contains(logs.String(), "run one process only") {
		t.Errorf("no warning:\n%s", logs.String())
	}
}
