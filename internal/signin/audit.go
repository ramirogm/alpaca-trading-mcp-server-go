package signin

import (
	"context"
	"log/slog"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Audit outcomes.
const (
	OutcomeOK            = "ok"
	OutcomeToolError     = "tool_error"
	OutcomeProtocolError = "protocol_error"
	// OutcomeInputRequired is a call answered with a request for the
	// person's confirmation (see internal/alpacamcp/confirm.go); the client
	// calls the tool again with the answer, which is logged on its own line.
	OutcomeInputRequired = "input_required"
	// OutcomeMixed is a batch call (close all positions, cancel all
	// orders) in which Alpaca accepted some items and rejected others.
	OutcomeMixed = "mixed"
	// OutcomeUnknown is a call whose effect at Alpaca is not known, such as
	// a batch item without a readable status.
	OutcomeUnknown = "unknown"
)

// OutcomeMetaKey is the _meta key in which a tool reports an outcome that
// IsError alone cannot carry: OutcomeMixed or OutcomeUnknown, or the batch
// outcomes accepted, rejected and nothing_to_do. ItemsMetaKey holds the
// batch's counts as a map of outcome to number.
const (
	OutcomeMetaKey = "alpaca-mcp/outcome"
	ItemsMetaKey   = "alpaca-mcp/items"
)

// AuditMiddleware logs one line per tools/call with the tool, the signed-in
// user and email, the client, the outcome and the duration. It never logs
// arguments, results, headers or tokens.
func AuditMiddleware(logger *slog.Logger) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			start := time.Now()
			res, err := next(ctx, method, req)

			tool := ""
			if p, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && p != nil {
				tool = p.Name
			}
			caller, _ := CallerFrom(ctx, req.GetExtra())
			outcome := OutcomeOK
			var items any
			if err != nil {
				outcome = OutcomeProtocolError
			} else if r, ok := res.(*mcp.CallToolResult); ok && r != nil {
				switch reported, _ := r.Meta[OutcomeMetaKey].(string); {
				case len(r.InputRequests) > 0:
					outcome = OutcomeInputRequired
				case reported == OutcomeMixed || reported == OutcomeUnknown:
					outcome = reported
				case r.IsError:
					outcome = OutcomeToolError
				}
				items = r.Meta[ItemsMetaKey]
			}
			attrs := []any{
				"tool", tool,
				"user", caller.User,
				"email", caller.Email,
				"client", caller.Client,
				"outcome", outcome,
				"duration_ms", time.Since(start).Milliseconds(),
			}
			if counts, ok := items.(map[string]int); ok {
				// Counts only: never symbols, order IDs or messages.
				for _, k := range []string{"accepted", "rejected", "unknown"} {
					attrs = append(attrs, "items_"+k, counts[k])
				}
			}
			logger.Info("tool call", attrs...)
			return res, err
		}
	}
}
