package alpacamcp

import (
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Every tool that changes something at Alpaca has an entry in writePolicies,
// written by hand. The entry decides three things:
//
//   - the hints the tool advertises (destructive, idempotent);
//   - whether the person must approve each call, and the checkbox title;
//   - that the tool's arguments are checked strictly (validate.go).
//
// Approval is decided here and only here, never from the hints, so a wrong
// hint cannot switch approval off. A generated operation that is not a GET
// and has no entry stops the server at startup (policyFor), and
// TestEveryWriteToolHasAPolicy fails, so a new endpoint cannot become a tool
// without a decision.

// toolPolicy is the decision for one tool that changes something.
type toolPolicy struct {
	// Destructive: it can remove or overwrite something, or commit money.
	Destructive bool
	// Idempotent: repeating the same call has no further effect. When in
	// doubt this is false, so clients do not retry it on their own.
	Idempotent bool
	// Approval is the title of the checkbox the person ticks. Empty means
	// the tool runs without asking.
	Approval string
	// Why records the reason for this decision.
	Why string
	// Check says how to find out whether a call took effect when its
	// answer is lost.
	Check string
}

const (
	checkOrder     = "Look the order up with get_order_by_client_id, or find it with get_orders and status=all."
	checkPositions = "Check get_all_positions, and get_orders with status=all for closing orders."
	checkWatchlist = "Read the watchlists back with get_watchlists."
)

var writePolicies = map[string]toolPolicy{
	// --- Orders: these spend or raise money ---
	"place_stock_order": {Destructive: true, Approval: "Place this order",
		Why:   "Buys or sells shares: spends cash or margin, or opens a short.",
		Check: checkOrder},
	"place_crypto_order": {Destructive: true, Approval: "Place this order",
		Why:   "Buys or sells crypto with the account's cash.",
		Check: checkOrder},
	"place_option_order": {Destructive: true, Approval: "Place this order",
		Why:   "Buys or sells option contracts, which can expire worthless or be assigned.",
		Check: checkOrder},
	"replace_order_by_id": {Destructive: true, Approval: "Replace this order",
		Why:   "Changes the terms of a live order. Each replacement creates a new order, so a repeat acts on a different order.",
		Check: "Look up the original order with get_order_by_id: if its status is replaced, replaced_by names the new order; if it is still open with the old terms, the replacement did not happen."},
	"cancel_order_by_id": {Destructive: true, Idempotent: true,
		Why: "Cancels one order the caller names by ID. It cannot buy, sell or spend; it can remove a protective stop. " +
			"Cancelling an order that is already cancelled changes nothing.",
		Check: "Look the order up with get_order_by_id: its status says whether it is canceled, pending_cancel or filled."},
	"cancel_all_orders": {Destructive: true, Idempotent: true, Approval: "Cancel all open orders",
		Why:   "Removes every open order at once, including the stop-loss and take-profit orders that protect positions.",
		Check: "Check get_orders with status=all."},

	// --- Positions ---
	"close_position": {Destructive: true, Approval: "Close this position",
		Why:   "Places an order that sells or buys back a position. Repeating a partial close closes more.",
		Check: checkPositions},
	"close_all_positions": {Destructive: true, Approval: "Close all positions",
		Why:   "Places a closing order for every position, and can cancel all open orders first.",
		Check: checkPositions},
	"exercise_options_position": {Destructive: true, Approval: "Exercise this contract",
		Why:   "Turns contracts into shares, which costs or delivers the strike price for every share.",
		Check: "Check get_open_position and get_account_activities."},
	"do_not_exercise_options_position": {Destructive: true, Idempotent: true, Approval: "Do not exercise this contract",
		Why:   "Stops an in-the-money contract from being exercised at expiry, so its value can be lost.",
		Check: "Check get_open_position. The instruction itself cannot be read back."},

	// --- Account ---
	"update_account_config": {Destructive: true, Idempotent: true, Approval: "Change these account settings",
		Why:   "Changes margin, shorting, the options level or overnight trading, or blocks all new orders.",
		Check: "Read the settings back with get_account_config."},

	// --- Locates (short selling, live accounts only) ---
	"create_locate": {Approval: "Request this locate",
		Why:   "Reserves shares to borrow for a short sale and charges a fee for each share.",
		Check: "Check get_locates."},

	// --- Watchlists: lists of symbols; they cannot trade or move money ---
	"create_watchlist": {
		Why:   "Creates a list of symbols. A repeat creates another list.",
		Check: checkWatchlist},
	"update_watchlist_by_id": {Destructive: true, Idempotent: true,
		Why:   "Replaces a list's name and symbols.",
		Check: checkWatchlist},
	"delete_watchlist_by_id": {Destructive: true, Idempotent: true,
		Why:   "Deletes a list of symbols.",
		Check: checkWatchlist},
	"add_asset_to_watchlist_by_id": {
		Why:   "Adds a symbol to a list.",
		Check: checkWatchlist},
	"remove_asset_from_watchlist_by_id": {Destructive: true, Idempotent: true,
		Why:   "Removes a symbol from a list.",
		Check: checkWatchlist},
}

// needsApproval reports whether calls to the tool wait for the person.
func needsApproval(name string) bool {
	return writePolicies[name].Approval != ""
}

// approvalTitle is the checkbox title for an approval prompt.
func approvalTitle(name string) string {
	if t := writePolicies[name].Approval; t != "" {
		return t
	}
	return "Confirm"
}

// policyFor returns the hints for a generated tool. A GET or HEAD is read
// only. Any other method needs an entry in writePolicies; without one it is
// an error, so the server does not start.
func policyFor(name, method, title string) (*mcp.ToolAnnotations, error) {
	if p, ok := writePolicies[name]; ok {
		return writeAnnotations(title, p), nil
	}
	if method == http.MethodGet || method == http.MethodHead {
		return readOnlyAnnotations(title), nil
	}
	return nil, fmt.Errorf("tool %q changes state (HTTP %s) but has no entry in writePolicies (policy.go)", name, method)
}

// policyAnnotations returns the hints for a hand-written tool that changes
// state. It panics without a policy: that is a programming error, and
// TestEveryWriteToolHasAPolicy catches it before release.
func policyAnnotations(name, title string) *mcp.ToolAnnotations {
	p, ok := writePolicies[name]
	if !ok {
		panic("no writePolicies entry for " + name)
	}
	return writeAnnotations(title, p)
}

func writeAnnotations(title string, p toolPolicy) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: ptr(p.Destructive),
		IdempotentHint:  p.Idempotent,
		OpenWorldHint:   ptr(true),
	}
}
