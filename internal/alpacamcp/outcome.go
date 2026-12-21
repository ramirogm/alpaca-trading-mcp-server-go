package alpacamcp

import (
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// Outcomes of a call that changes something. A call's outcome is in its
// result's _meta (signin.OutcomeMetaKey), and in the payload of errors and
// batches, so a client can act on it without parsing messages.
const (
	// OutcomeAccepted: Alpaca accepted the request. For an order, that it
	// was placed; it can still be rejected or cancelled later.
	OutcomeAccepted = "accepted"
	// OutcomeFilled: the order was filled at once.
	OutcomeFilled = "filled"
	// OutcomeRejected: Alpaca answered that it did not do it (HTTP 4xx, or
	// an order in status rejected).
	OutcomeRejected = "rejected"
	// OutcomeNotSent: the request never left this server (no connection).
	OutcomeNotSent = "not_sent"
	// OutcomeUnknown: the request may have reached Alpaca, but its answer
	// was lost or does not say (timeout, dropped connection, HTTP 5xx).
	OutcomeUnknown = signin.OutcomeUnknown
	// OutcomeMixed: a batch with some items accepted and some rejected.
	OutcomeMixed = signin.OutcomeMixed
	// OutcomeNothingToDo: a batch with no items.
	OutcomeNothingToDo = "nothing_to_do"
)

// outcomeResult is a tool payload together with its outcome, which the tool
// handler (addGatedTool) reports in _meta and the audit log reads.
type outcomeResult struct {
	payload any
	outcome string
	counts  map[string]int // batches only
}

// neverSent reports whether a transport error happened before the request
// could leave: no connection was made.
func neverSent(err error) bool {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// lostReason names why an answer is missing, for messages and the payload.
func lostReason(err error) string {
	switch {
	case isTimeout(err):
		return "timeout"
	case strings.Contains(err.Error(), "context canceled"):
		return "cancelled"
	default:
		return "connection_lost"
	}
}

// writeTransportError is the result of a write whose request failed in
// transport. what names the request ("The order"), check says how to find
// out what happened.
func writeTransportError(err error, what, check string, extra ...any) outcomeResult {
	if neverSent(err) {
		return outcomeResult{outcome: OutcomeNotSent, payload: errorPayload(
			"Could not connect to Alpaca ("+err.Error()+"), so nothing was sent.",
			append([]any{"code", OutcomeNotSent, "outcome", OutcomeNotSent}, extra...)...)}
	}
	reason := lostReason(err)
	fields := []any{"code", "outcome_unknown", "outcome", OutcomeUnknown, "reason", reason}
	if reason == "timeout" {
		fields = append(fields, "timeout", true)
	}
	return outcomeResult{outcome: OutcomeUnknown, payload: errorPayload(
		fmt.Sprintf("%s was sent, but Alpaca's answer was lost (%s), so it is not known whether it took effect. "+
			"%s Do not send it again until you know.", what, strings.ReplaceAll(reason, "_", " "), check),
		append(fields, extra...)...)}
}

// writeHTTPError is the result of a write that Alpaca answered with an
// error status. 4xx is a refusal; 5xx does not say what happened.
func writeHTTPError(r *apiResponse, rejectedMsg, what, check string, extra ...any) outcomeResult {
	if r.Status < 500 {
		p := apiErrorPayload(rejectedMsg, r)
		e := p["error"].(map[string]any)
		e["outcome"] = OutcomeRejected
		for i := 0; i+1 < len(extra); i += 2 {
			if k, ok := extra[i].(string); ok {
				e[k] = extra[i+1]
			}
		}
		return outcomeResult{outcome: OutcomeRejected, payload: p}
	}
	return outcomeResult{outcome: OutcomeUnknown, payload: errorPayload(
		fmt.Sprintf("Alpaca answered HTTP %d, which does not say whether %s took effect. "+
			"%s Do not send it again until you know.", r.Status, strings.ToLower(what[:1])+what[1:], check),
		append([]any{"code", "outcome_unknown", "outcome", OutcomeUnknown, "reason", fmt.Sprintf("http_%d", r.Status),
			"http_status", r.Status, "detail", errorDetail(r)}, extra...)...)}
}
