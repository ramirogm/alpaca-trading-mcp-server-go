package alpacamcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// Batch tools act on many positions or orders in one request. Alpaca answers
// HTTP 207 with one result per item, each with its own HTTP status. The
// request as a whole succeeding says nothing about the items, so the reply is
// read item by item before it is returned or audited.

// Outcomes of a batch call, also used per item. They are shared with the
// audit log (signin.OutcomeMixed, signin.OutcomeUnknown).
const (
	OutcomeAccepted    = "accepted"
	OutcomeRejected    = "rejected"
	OutcomeMixed       = signin.OutcomeMixed
	OutcomeUnknown     = signin.OutcomeUnknown
	OutcomeNothingToDo = "nothing_to_do"
)

// batchKind describes one batch tool.
type batchKind struct {
	tool   string
	what   string // "position" or "order"
	idKey  string // the item field that names it: "symbol" or "id"
	idName string // the name of that field in the reply
	// accepted explains what an accepted item means.
	accepted string
	// check names the tools to check the real state with.
	check string
}

var batchTools = map[string]batchKind{
	"close_all_positions": {
		tool: "close_all_positions", what: "position", idKey: "symbol", idName: "symbol",
		accepted: "Accepted means Alpaca accepted a closing order, not that the position is closed: " +
			"the order can still be pending, partly filled or rejected later.",
		check: "get_all_positions and get_orders",
	},
	"cancel_all_orders": {
		tool: "cancel_all_orders", what: "order", idKey: "id", idName: "order_id",
		accepted: "Accepted means Alpaca accepted the cancel request: an order can still fill " +
			"before the cancel takes effect.",
		check: "get_orders",
	},
}

// batchPayload is the payload of a batch tool. Its own type lets the tool
// handler find the outcome to report in _meta.
type batchPayload map[string]any

// interpretBatch reads a successful (2xx) batch reply. It returns the
// payload and whether the call counts as failed: when nothing was accepted
// and something was rejected or is unknown.
func interpretBatch(k batchKind, r *apiResponse) (any, bool) {
	body := bytes.TrimSpace(r.Body)
	v, err := decodeJSON(body)
	list, isList := v.([]any)
	if len(body) == 0 || (err == nil && isList && len(list) == 0) {
		return batchPayload{
			"outcome":     OutcomeNothingToDo,
			"http_status": r.Status,
			"counts":      map[string]int{OutcomeAccepted: 0, OutcomeRejected: 0, OutcomeUnknown: 0},
			"results":     []any{},
			"message":     fmt.Sprintf("There was no open %s, so nothing was done.", k.what),
		}, false
	}
	if err != nil || !isList {
		return batchPayload{
			"outcome":      OutcomeUnknown,
			"http_status":  r.Status,
			"counts":       map[string]int{OutcomeAccepted: 0, OutcomeRejected: 0, OutcomeUnknown: 0},
			"raw_response": truncate(string(body), 4096),
			"message": fmt.Sprintf("Alpaca's reply could not be read, so it is not known which %ss were affected. "+
				"Check %s before doing anything else, and do not call %s again until you have.", k.what, k.check, k.tool),
		}, true
	}

	counts := map[string]int{OutcomeAccepted: 0, OutcomeRejected: 0, OutcomeUnknown: 0}
	results := make([]any, 0, len(list))
	var rejected, unknown []string
	for _, item := range list {
		m, _ := item.(map[string]any)
		id := text(m, k.idKey)
		status, ok := itemStatus(m["status"])
		res := map[string]any{k.idName: id}
		if ok {
			res["http_status"] = status
		}
		out := OutcomeUnknown
		switch {
		case ok && status >= 200 && status < 300:
			out = OutcomeAccepted
		case ok && status >= 400 && status < 500:
			out = OutcomeRejected
		}
		res["outcome"] = out
		counts[out]++
		if b, _ := m["body"].(map[string]any); b != nil {
			if out == OutcomeAccepted {
				if oid := text(b, "id"); oid != "" {
					res["order_id"] = oid
				}
				if st := text(b, "status"); st != "" {
					res["order_status"] = st
				}
			} else {
				if msg := text(b, "message"); msg != "" {
					res["error"] = msg
				}
				if c := text(b, "code"); c != "" {
					res["error_code"] = c
				}
			}
		}
		if id == "" {
			id = "(unnamed)"
		}
		switch out {
		case OutcomeRejected:
			rejected = append(rejected, id)
		case OutcomeUnknown:
			unknown = append(unknown, id)
		}
		results = append(results, res)
	}

	n, acc := len(list), counts[OutcomeAccepted]
	var outcome, msg string
	switch {
	case len(unknown) > 0:
		outcome = OutcomeUnknown
		msg = fmt.Sprintf("The result for %d of the %d %ss is not known (%s). Check %s before doing anything else, "+
			"and do not call %s again.", len(unknown), n, k.what, list10(unknown), k.check, k.tool)
	case acc > 0 && len(rejected) > 0:
		outcome = OutcomeMixed
		msg = fmt.Sprintf("Alpaca accepted %d and rejected %d of the %d %ss. Rejected: %s. "+
			"Do not call %s again: deal with each rejected %s on its own. %s",
			acc, len(rejected), n, k.what, list10(rejected), k.tool, k.what, k.accepted)
	case len(rejected) > 0:
		outcome = OutcomeRejected
		msg = fmt.Sprintf("Alpaca rejected all %d %ss, so nothing was done. Each result says why. "+
			"Do not call %s again: deal with each %s on its own.", n, k.what, k.tool, k.what)
	default:
		outcome = OutcomeAccepted
		msg = fmt.Sprintf("Alpaca accepted all %d %ss. %s Check %s for the final state.", n, k.what, k.accepted, k.check)
	}
	return batchPayload{
		"outcome":     outcome,
		"http_status": r.Status,
		"counts":      counts,
		"results":     results,
		"message":     msg,
	}, acc == 0
}

// itemStatus reads an item's HTTP status.
func itemStatus(v any) (int, bool) {
	var s string
	switch x := v.(type) {
	case json.Number:
		s = x.String()
	case string:
		s = x
	case float64:
		s = strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	return n, err == nil
}

// list10 joins up to ten names.
func list10(names []string) string {
	if len(names) > 10 {
		return strings.Join(names[:10], ", ") + fmt.Sprintf(" and %d more", len(names)-10)
	}
	return strings.Join(names, ", ")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
