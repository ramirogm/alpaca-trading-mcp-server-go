package alpacamcp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin"
)

// Human confirmation for tools that move money.
//
// A gated tool does not run on its first call. Instead it returns an
// input-required result (SEP-2322, protocol 2026-07-28) holding one form
// elicitation that asks the person to confirm, and a signed requestState that
// binds the answer to this exact tool call. The client shows the form and
// calls the tool again with the answer in inputResponses and the state echoed
// back. For clients on older protocol versions, the SDK's built-in
// multi-round-trip middleware turns the same result into a classic mid-call
// elicitation/create request, so one code path serves both.
//
// The answer is only honoured together with a valid, unexpired, unused state
// for the same tool and the same arguments. That stops a model or a raw client
// from skipping the prompt by sending its own inputResponses, and stops an
// approval for one order from being replayed for another.
//
// With sign-in on, the state also names the signed-in user and the OAuth
// client that made the call, so one person's approval cannot authorize a call
// made by another person, or by another client of the same person.
//
// With Options.WebApproval the person decides on a web page instead; see
// webapproval.go.

// confirmTools lists the tools that need confirmation, with the title of the
// checkbox the person ticks.
var confirmTools = map[string]string{
	"place_stock_order":         "Place this order",
	"place_crypto_order":        "Place this order",
	"place_option_order":        "Place this order",
	"replace_order_by_id":       "Replace this order",
	"close_position":            "Close this position",
	"close_all_positions":       "Close all positions",
	"exercise_options_position": "Exercise this contract",
}

const (
	confirmInputID   = "confirm"
	confirmField     = "confirm"
	confirmStateTTL  = 10 * time.Minute
	previewTimeout   = 5 * time.Second
	confirmKeyLength = 32
)

// confirmDescriptionNote is appended to the description of gated tools.
const confirmDescriptionNote = " The person is asked to confirm before it is sent to Alpaca."

// descriptionNote is the note for the way this gate asks.
func (g *confirmGate) descriptionNote() string {
	if g.web != nil {
		return webApprovalDescriptionNote
	}
	return confirmDescriptionNote
}

// liveNeedsFormsMessage is returned on a live account when the client cannot
// show the confirmation form.
const liveNeedsFormsMessage = "This is a live account, and this client cannot show the confirmation form " +
	"(it does not support form elicitation), so nothing was sent to Alpaca. " +
	"Use a client that supports elicitation forms, or turn on approval on a web page " +
	"(ALPACA_MCP_WEB_APPROVAL), or, to run without anyone confirming, set ALPACA_CONFIRM_ORDERS=false."

// declinedMessage is returned when the person does not confirm.
const declinedMessage = "The person declined this request. Nothing was sent to Alpaca. " +
	"Do not retry unless they ask."

// confirmGate decides whether a gated tool call may run.
type confirmGate struct {
	key     []byte
	now     func() time.Time
	logger  *slog.Logger
	preview *previewer
	web     *webGate // when set, approval happens on a web page instead

	mu   sync.Mutex
	used map[string]time.Time // nonce -> expiry of its state
}

func newConfirmGate(key []byte, now func() time.Time, logger *slog.Logger, p *previewer) (*confirmGate, error) {
	if len(key) == 0 {
		key = make([]byte, confirmKeyLength)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
	}
	return &confirmGate{key: key, now: now, logger: logger, preview: p, used: map[string]time.Time{}}, nil
}

// confirmState is the signed content of a requestState.
type confirmState struct {
	Tool     string `json:"tool"`
	ArgsHash string `json:"args_sha256"`
	Nonce    string `json:"nonce"`
	Exp      int64  `json:"exp"`
	// User and Client identify the signed-in caller; empty with sign-in
	// off.
	User   string `json:"user,omitempty"`
	Client string `json:"client,omitempty"`
}

// check returns nil when the call may run, or the result to return instead:
// either a request for confirmation or a refusal.
func (g *confirmGate) check(ctx context.Context, req *mcp.CallToolRequest, tool string, args map[string]any) *mcp.CallToolResult {
	if g.web != nil {
		return g.web.check(ctx, req, tool, args)
	}
	if caps := req.ClientCapabilities(); caps == nil || caps.Elicitation == nil ||
		(caps.Elicitation.Form == nil && caps.Elicitation.URL != nil) {
		if !g.preview.paper {
			// Real money: never run unconfirmed just because the client
			// cannot ask.
			g.logger.Warn("refused a live tool call: client cannot show confirmation forms", "tool", tool)
			return wrapResult(tool, outputRiskByName(tool), errorPayload(liveNeedsFormsMessage,
				"code", "confirmation_unavailable"), true)
		}
		g.logger.Warn("tool ran without human confirmation: client cannot show elicitation forms (paper account)", "tool", tool)
		return nil
	}

	argsHash := hashArgs(args)
	var params *mcp.CallToolParamsRaw
	var extra *mcp.RequestExtra
	if req != nil {
		params, extra = req.Params, req.Extra
	}
	caller, _ := signin.CallerFrom(ctx, extra)
	if params != nil && params.RequestState != "" {
		st, err := g.verify(params.RequestState, tool, argsHash, caller)
		if err == nil {
			answer, _ := params.InputResponses[confirmInputID].(*mcp.ElicitResult)
			if answer != nil {
				// The state is spent whatever the answer, so it cannot be
				// replayed with a different one.
				if !g.spend(st) {
					g.logger.Warn("confirmation state reused; asking again", "tool", tool)
				} else if answer.Action == "accept" && answer.Content[confirmField] == true {
					g.logger.Info("tool call confirmed by the person", "tool", tool)
					return nil
				} else {
					g.logger.Info("tool call declined by the person", "tool", tool, "action", answer.Action)
					return wrapResult(tool, outputRiskByName(tool),
						errorPayload(declinedMessage, "declined_by_user", true, "action", answer.Action), true)
				}
			}
		} else {
			g.logger.Warn("ignoring confirmation with invalid state; asking again", "tool", tool, "reason", err.Error())
		}
	} else if params != nil && len(params.InputResponses) > 0 {
		g.logger.Warn("ignoring confirmation sent without state; asking again", "tool", tool)
	}
	return g.ask(ctx, tool, args, argsHash, caller)
}

// ask builds the input-required result.
func (g *confirmGate) ask(ctx context.Context, tool string, args map[string]any, argsHash string, caller signin.Caller) *mcp.CallToolResult {
	pctx, cancel := context.WithTimeout(ctx, previewTimeout)
	defer cancel()
	message := g.preview.describe(pctx, tool, args)

	state, err := g.sign(tool, argsHash, caller)
	if err != nil {
		return wrapResult(tool, outputRiskByName(tool),
			errorPayload("could not prepare the confirmation: "+err.Error()), true)
	}
	title := confirmTools[tool]
	if title == "" {
		title = "Confirm"
	}
	return &mcp.CallToolResult{
		// The SDK always writes a content field. An empty list keeps it a
		// valid array; nil would put "content": null on the wire.
		Content: []mcp.Content{},
		InputRequests: mcp.InputRequestMap{
			confirmInputID: &mcp.ElicitParams{
				Mode:    "form",
				Message: message,
				RequestedSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						confirmField: map[string]any{
							"type":    "boolean",
							"title":   title,
							"default": false,
						},
					},
					"required": []string{confirmField},
				},
			},
		},
		RequestState: state,
	}
}

func (g *confirmGate) sign(tool, argsHash string, caller signin.Caller) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	payload, err := json.Marshal(confirmState{
		Tool:     tool,
		ArgsHash: argsHash,
		Nonce:    base64.RawURLEncoding.EncodeToString(nonce),
		Exp:      g.now().Add(confirmStateTTL).Unix(),
		User:     caller.User,
		Client:   caller.Client,
	})
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	return body + "." + base64.RawURLEncoding.EncodeToString(g.mac(body)), nil
}

func (g *confirmGate) mac(body string) []byte {
	m := hmac.New(sha256.New, g.key)
	m.Write([]byte(body))
	return m.Sum(nil)
}

var (
	errStateMalformed = errors.New("malformed state")
	errStateSignature = errors.New("bad signature")
	errStateExpired   = errors.New("expired")
	errStateMismatch  = errors.New("state is for a different call")
	errStateCaller    = errors.New("state was issued to a different user or client")
)

func (g *confirmGate) verify(state, tool, argsHash string, caller signin.Caller) (*confirmState, error) {
	body, sig, ok := strings.Cut(state, ".")
	if !ok {
		return nil, errStateMalformed
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return nil, errStateMalformed
	}
	if !hmac.Equal(gotSig, g.mac(body)) {
		return nil, errStateSignature
	}
	payload, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, errStateMalformed
	}
	var st confirmState
	if err := json.Unmarshal(payload, &st); err != nil {
		return nil, errStateMalformed
	}
	if g.now().Unix() > st.Exp {
		return nil, errStateExpired
	}
	if st.Tool != tool || st.ArgsHash != argsHash {
		return nil, errStateMismatch
	}
	if st.User != caller.User || st.Client != caller.Client {
		return nil, errStateCaller
	}
	return &st, nil
}

// spend marks the state's nonce as used. It reports false if it already was.
func (g *confirmGate) spend(st *confirmState) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for n, exp := range g.used {
		if now.After(exp) {
			delete(g.used, n)
		}
	}
	if _, seen := g.used[st.Nonce]; seen {
		return false
	}
	// Keep the nonce a little past expiry so clock skew cannot revive it.
	g.used[st.Nonce] = time.Unix(st.Exp, 0).Add(time.Minute)
	return true
}

// hashArgs hashes the arguments as canonical JSON (encoding/json sorts map
// keys), so a retry that re-encodes them differently still matches.
func hashArgs(args map[string]any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if args == nil {
		args = map[string]any{}
	}
	if err := enc.Encode(args); err != nil {
		return ""
	}
	sum := sha256.Sum256(buf.Bytes())
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
