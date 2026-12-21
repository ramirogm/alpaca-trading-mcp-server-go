package alpacamcp

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/approval"
	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// WebApproval makes the tools that need approval (policy.go) wait for an approval that the
// signed-in person gives on a web page (internal/approval), instead of one
// the client reports.
type WebApproval struct {
	Store *approval.Store
	// URL is the origin of the approval pages, without a trailing slash.
	URL string
	// Wait is how long a call waits for the decision once the client says the
	// person is done. Default 30 s: people often return to the client first,
	// and clients commonly give up on a call after 60 s.
	Wait time.Duration
}

const defaultApprovalWait = 30 * time.Second

// webApprovalDescriptionNote is appended to the description of gated tools.
const webApprovalDescriptionNote = " The person approves it on a web page before it is sent to Alpaca. " +
	"If the result says approval is needed, ask them to approve it, then call again with exactly the same arguments."

// webGate is the confirmGate's web-approval mode. There is no other way
// through: a client that cannot open links gets an error naming the page, and
// nothing runs without an approval in the store.
type webGate struct {
	WebApproval
	preview *previewer
	logger  *slog.Logger
}

// check returns nil when the call may run, or the result to return instead.
func (g *webGate) check(ctx context.Context, req *mcp.CallToolRequest, tool string, args map[string]any) *mcp.CallToolResult {
	refuse := func(message, code string, extra ...any) *mcp.CallToolResult {
		return wrapResult(tool, outputRiskByName(tool),
			errorPayload(message, append([]any{"code", code, "approval_page", g.URL + "/approvals"}, extra...)...), true)
	}
	caller, _ := signin.CallerFrom(ctx, req.Extra)
	if caller.User == "" {
		g.logger.Warn("refused a tool call that needs web approval: nobody is signed in", "tool", tool)
		return refuse("This needs the approval of a signed-in person, and this connection has none. Nothing was sent to Alpaca.", "sign_in_required")
	}
	key := approval.Key{Tool: tool, ArgsHash: hashArgs(args), User: caller.User, Client: caller.Client}

	// The requestState is only the ID of a stored request. It needs no
	// signature: it counts only if the stored request is for exactly this
	// call, and the answer is read from the store.
	if p := req.Params; p != nil && p.RequestState != "" {
		r, ok := g.Store.Find(p.RequestState, key)
		answer, _ := p.InputResponses[confirmInputID].(*mcp.ElicitResult)
		switch {
		case !ok:
			g.logger.Warn("ignoring approval state that is not for this call; asking again", "tool", tool)
		case answer != nil && answer.Action != "accept":
			g.Store.Withdraw(r.ID, key)
			g.logger.Info("approval link declined in the client", "tool", tool, "approval", r.ID, "action", answer.Action)
			msg := declinedMessage
			if strings.HasPrefix(g.URL, "http://") {
				msg += " If they never saw a link, their app may refuse http links; the approval page then needs https (see ALPACA_MCP_APPROVAL_URL)."
			}
			return refuse(msg, "declined_in_client", "declined_by_user", true, "action", answer.Action)
		default:
			if r.Status == approval.Pending {
				g.Store.Wait(ctx, r.ID, g.Wait)
			}
			if _, ok := g.Store.ClaimApproved(r.ID, key); ok {
				return g.run(tool, r.ID)
			}
			r, _ = g.Store.Find(r.ID, key)
			switch r.Status {
			case approval.Pending:
				return refuse("The person has not approved this yet. Nothing was sent to Alpaca. "+
					"Ask them to open the approval page, sign in and decide; then call this tool again with exactly the same arguments.",
					"approval_pending", "summary", r.Summary)
			case approval.Rejected:
				return refuse(declinedMessage, "declined_by_user", "declined_by_user", true)
			default:
				return refuse("This approval was already used or has expired. This call sent nothing to Alpaca. "+
					"If the person still wants it, call this tool again to ask for a new approval.", "approval_"+string(r.Status))
			}
		}
	} else if r, ok := g.Store.ClaimApproved("", key); ok {
		// Approved after an earlier call had given up waiting.
		return g.run(tool, r.ID)
	}

	describe := func(ctx context.Context) string {
		ctx, cancel := context.WithTimeout(ctx, previewTimeout)
		defer cancel()
		return g.preview.summary(ctx, tool, args)
	}
	r, err := g.Store.Open(approval.Request{
		Key: key, Args: args, Paper: g.preview.paper, Summary: describe(ctx), Refresh: describe,
	})
	if err != nil {
		return refuse("Could not ask for approval: "+err.Error()+". Nothing was sent to Alpaca.", "approval_unavailable")
	}
	g.logger.Info("waiting for approval on the web page", "tool", tool, "user", caller.User, "client", caller.Client, "approval", r.ID)
	message := g.preview.mode() + " " + r.Summary

	if caps := req.ClientCapabilities(); caps == nil || caps.Elicitation == nil || caps.Elicitation.URL == nil {
		// The list page is a fixed address, so the link carries nothing that
		// must not pass through the model.
		return refuse("The person must approve this first. Nothing was sent to Alpaca. Ask them to open "+
			g.URL+"/approvals, sign in and decide; then call this tool again with exactly the same arguments.",
			"approval_required", "summary", message)
	}
	link := &mcp.ElicitParams{
		Mode:    "url",
		Message: message + "\nOpen the page to approve or reject it, then return here and continue.",
		URL:     g.URL + "/approvals/" + r.ID,
	}
	if p := req.Params; p == nil || p.Meta[mcp.MetaKeyClientCapabilities] == nil {
		// Protocol 2025-11-25 requires an ID; 2026-07-28 removed it.
		link.ElicitationID = r.ID
		go g.announceDecision(ctx, req.Session, r.ID, key)
	}
	return &mcp.CallToolResult{
		Content:       []mcp.Content{}, // not nil: see confirmGate.ask
		InputRequests: mcp.InputRequestMap{confirmInputID: link},
		RequestState:  r.ID,
	}
}

// announceDecision tells the client when the person has decided, so it can
// continue by itself instead of waiting for them to return and say so. This
// carries no decision: the client still gets its answer from the store. ctx is
// the tool call's: it routes the message to the call's stream and ends with
// the call. Protocol 2026-07-28 has no such message.
func (g *webGate) announceDecision(ctx context.Context, ss *mcp.ServerSession, id string, key approval.Key) {
	g.Store.Wait(ctx, id, approval.TTL)
	if r, ok := g.Store.Find(id, key); ctx.Err() != nil || !ok ||
		(r.Status != approval.Approved && r.Status != approval.Rejected) {
		return
	}
	if err := ss.NotifyElicitationComplete(ctx, &mcp.ElicitationCompleteParams{ElicitationID: id}); err != nil && ctx.Err() == nil {
		g.logger.Warn("could not tell the client about the decision", "approval", id, "error", err)
	}
}

func (g *webGate) run(tool, id string) *mcp.CallToolResult {
	g.logger.Info("tool call approved on the web page", "tool", tool, "approval", id)
	return nil
}
