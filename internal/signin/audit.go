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
			if err != nil {
				outcome = OutcomeProtocolError
			} else if r, ok := res.(*mcp.CallToolResult); ok && r != nil {
				if len(r.InputRequests) > 0 {
					outcome = OutcomeInputRequired
				} else if r.IsError {
					outcome = OutcomeToolError
				}
			}
			logger.Info("tool call",
				"tool", tool,
				"user", caller.User,
				"email", caller.Email,
				"client", caller.Client,
				"outcome", outcome,
				"duration_ms", time.Since(start).Milliseconds(),
			)
			return res, err
		}
	}
}
