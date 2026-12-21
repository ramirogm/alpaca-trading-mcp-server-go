package alpacamcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Checking the arguments of a tool that changes something.
//
// The SDK does not check arguments against the input schema, and the
// handlers read only the names they know. Without this, a misspelled size
// such as "quantity" was dropped, and close_position closed the whole
// position, and a string "true" was sent where the preview read false.
//
// So the arguments of every tool that is not read-only are checked before
// the confirmation gate sees them: unknown names, wrong types and values
// outside an enum are refused, and the order and close tools apply their own
// rules on top. What comes out is normalized (exact decimal strings, defaults
// filled in), and it is that one map the gate hashes, the prompt describes
// and the handler sends. The person approves exactly what reaches Alpaca.
//
// Rules here cover the shape of a request. Whether Alpaca accepts it for this
// account, asset and session stays Alpaca's decision.

// argError is a problem with one argument.
type argError struct {
	Field  string
	Reason string
}

func (e *argError) Error() string {
	if e.Field == "" {
		return e.Reason
	}
	return fmt.Sprintf("argument %q %s", e.Field, e.Reason)
}

func badArg(field, format string, a ...any) *argError {
	return &argError{Field: field, Reason: fmt.Sprintf(format, a...)}
}

// isWriteTool reports whether a tool can change something, and so has its
// arguments checked. A tool in writePolicies always is, whatever its hints
// say; so is any other tool not marked read only.
func isWriteTool(t *mcp.Tool) bool {
	if _, ok := writePolicies[t.Name]; ok {
		return true
	}
	return t.Annotations == nil || !t.Annotations.ReadOnlyHint
}

// closeSchema returns a copy of a tool whose input schema refuses unknown
// properties, so the advertised schema says what checkWriteArgs enforces.
func closeSchema(t *mcp.Tool) *mcp.Tool {
	s, ok := t.InputSchema.(map[string]any)
	if !ok {
		return t
	}
	c := *t
	s = maps.Clone(s)
	s["additionalProperties"] = false
	c.InputSchema = s
	return &c
}

// writeRules holds the tool-specific checks. Each gets arguments that already
// passed the schema check and returns them normalized.
var writeRules = map[string]func(map[string]any) (map[string]any, error){
	"place_stock_order":   stockOrderRules,
	"place_crypto_order":  cryptoOrderRules,
	"place_option_order":  optionOrderRules,
	"close_position":      closePositionRules,
	"replace_order_by_id": replaceOrderRules,
}

// checkWriteArgs checks a write tool's arguments and returns them
// normalized.
func checkWriteArgs(t *mcp.Tool, args map[string]any) (map[string]any, error) {
	s, _ := t.InputSchema.(map[string]any)
	if err := checkObject("", s, args); err != nil {
		return nil, err
	}
	if rule := writeRules[t.Name]; rule != nil {
		return rule(args)
	}
	return args, nil
}

// checkObject checks args against an object schema: no unknown properties,
// and each value of an allowed type and in its enum. A null value counts as
// absent here; the tool rules refuse it where absence would change meaning.
func checkObject(prefix string, s map[string]any, args map[string]any) error {
	props, _ := s["properties"].(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(args)) {
		ps, known := props[k].(map[string]any)
		if !known {
			names := slices.Sorted(maps.Keys(props))
			allowed := "it takes no arguments"
			if len(names) > 0 {
				allowed = "allowed: " + strings.Join(names, ", ")
			}
			return badArg(prefix+k, "is not a parameter of this tool (%s)", allowed)
		}
		if args[k] == nil {
			continue
		}
		if err := checkValue(prefix+k, ps, args[k]); err != nil {
			return err
		}
	}
	return nil
}

// checkValue checks one value against a property schema's type and enum.
func checkValue(field string, ps map[string]any, v any) error {
	types := schemaTypes(ps)
	if len(types) > 0 && !slices.ContainsFunc(types, func(t string) bool { return valueIs(t, v) }) {
		return badArg(field, "must be %s", strings.Join(types, " or "))
	}
	if list, ok := v.([]any); ok {
		if items, _ := ps["items"].(map[string]any); items != nil {
			for i, item := range list {
				if err := checkValue(fmt.Sprintf("%s[%d]", field, i), items, item); err != nil {
					return err
				}
			}
		}
	}
	if enum, ok := ps["enum"].([]any); ok && len(enum) > 0 {
		got := scalarString(v)
		if !slices.ContainsFunc(enum, func(e any) bool { return scalarString(e) == got }) {
			opts := make([]string, len(enum))
			for i, e := range enum {
				opts[i] = scalarString(e)
			}
			return badArg(field, "must be one of %s", strings.Join(opts, ", "))
		}
	}
	return nil
}

func schemaTypes(ps map[string]any) []string {
	switch t := ps["type"].(type) {
	case string:
		return []string{t}
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// valueIs reports whether v is acceptable for a JSON Schema type. A number
// is accepted where a string is expected, and a decimal string where a
// number is, as before; a string is never accepted as a boolean.
func valueIs(typ string, v any) bool {
	switch typ {
	case "string":
		switch v.(type) {
		case string, json.Number:
			return true
		}
	case "number":
		_, err := decimalValue(v)
		return err == nil
	case "integer":
		s, err := decimalValue(v)
		return err == nil && !strings.Contains(s, ".")
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "null":
		return v == nil
	}
	return false
}

// plainDecimal is a decimal written out in full: no exponent, no spaces.
var plainDecimal = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)$`)

// maxDecimalLen bounds a decimal so that the prompt can show all of it.
const maxDecimalLen = 32

// decimalValue returns a decimal given as a JSON number or a string, written
// exactly as given (minus surrounding spaces and a leading +).
func decimalValue(v any) (string, error) {
	var s string
	switch t := v.(type) {
	case json.Number:
		s = t.String()
	case string:
		s = strings.TrimSpace(t)
	case float64: // only from callers that decoded without UseNumber
		s = strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return "", fmt.Errorf("must be a decimal number")
	}
	switch {
	case s == "":
		return "", fmt.Errorf("must not be empty")
	case len(s) > maxDecimalLen:
		return "", fmt.Errorf("has more than %d characters", maxDecimalLen)
	case !plainDecimal.MatchString(s):
		return "", fmt.Errorf("must be a plain decimal such as 12.5, without an exponent")
	}
	return strings.TrimPrefix(s, "+"), nil
}

// decimalSign is -1, 0 or 1 for a string decimalValue accepted.
func decimalSign(s string) int {
	neg := strings.HasPrefix(s, "-")
	if strings.Trim(strings.TrimPrefix(s, "-"), "0.") == "" {
		return 0
	}
	if neg {
		return -1
	}
	return 1
}

// --- the tool rules ---

// orderArgs normalizes order arguments in place, collecting the first error.
type orderArgs struct {
	in, out map[string]any
	err     error
}

func newOrderArgs(args map[string]any) *orderArgs {
	return &orderArgs{in: args, out: maps.Clone(args)}
}

func (o *orderArgs) fail(e *argError) {
	if o.err == nil {
		o.err = e
	}
}

// has reports whether the caller gave the argument at all, null and empty
// included: a size that is present but unusable is an error, never "absent".
func (o *orderArgs) has(k string) bool {
	_, ok := o.in[k]
	return ok
}

// decimal normalizes a decimal argument. want is "positive" or "any".
func (o *orderArgs) decimal(k, want string) string {
	if !o.has(k) {
		return ""
	}
	if o.in[k] == nil {
		o.fail(badArg(k, "is null; leave it out instead"))
		return ""
	}
	s, err := decimalValue(o.in[k])
	if err != nil {
		o.fail(badArg(k, "%v", err))
		return ""
	}
	if want == "positive" && decimalSign(s) <= 0 {
		o.fail(badArg(k, "must be greater than zero"))
		return ""
	}
	o.out[k] = s
	return s
}

// choice normalizes a lowercase string argument that must be one of opts.
// def is used when it is absent; "" means it stays absent.
func (o *orderArgs) choice(k, def string, opts ...string) string {
	v, _ := o.in[k].(string)
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		if o.has(k) && o.in[k] != nil {
			o.fail(badArg(k, "must not be empty"))
			return ""
		}
		if def == "" {
			delete(o.out, k)
			return ""
		}
		v = def
	}
	if !slices.Contains(opts, v) {
		o.fail(badArg(k, "must be one of %s", strings.Join(opts, ", ")))
		return ""
	}
	o.out[k] = v
	return v
}

// required normalizes a string argument that must be present and non-empty.
func (o *orderArgs) required(k string) string {
	v, _ := o.in[k].(string)
	v = strings.TrimSpace(v)
	if v == "" {
		o.fail(badArg(k, "is required"))
		return ""
	}
	o.out[k] = v
	return v
}

// forbid refuses arguments that make no sense with the rest.
func (o *orderArgs) forbid(why string, keys ...string) {
	for _, k := range keys {
		if o.has(k) {
			o.fail(badArg(k, "is not allowed %s", why))
		}
	}
}

func (o *orderArgs) done() (map[string]any, error) {
	if o.err != nil {
		return nil, o.err
	}
	return o.out, nil
}

var sides = []string{"buy", "sell"}

// sizeRules allows exactly one of qty and notional.
func (o *orderArgs) sizeRules(typ string) {
	o.decimal("qty", "positive")
	notional := o.decimal("notional", "positive")
	switch {
	case o.has("qty") && o.has("notional"):
		o.fail(badArg("notional", "cannot be combined with qty; give one of them"))
	case !o.has("qty") && !o.has("notional"):
		o.fail(badArg("qty", "is required (or give notional instead)"))
	case notional != "" && typ != "market":
		o.fail(badArg("notional", `is only allowed with type "market"`))
	}
}

// priceRules checks that each price is given exactly when the type needs it.
func (o *orderArgs) priceRules(typ string) {
	needLimit := typ == "limit" || typ == "stop_limit"
	needStop := typ == "stop" || typ == "stop_limit"
	o.decimal("limit_price", "positive")
	o.decimal("stop_price", "positive")
	if needLimit && !o.has("limit_price") {
		o.fail(badArg("limit_price", "is required for type %q", typ))
	}
	if !needLimit {
		o.forbid(fmt.Sprintf("with type %q (did you mean type \"limit\"?)", typ), "limit_price")
	}
	if needStop && !o.has("stop_price") {
		o.fail(badArg("stop_price", "is required for type %q", typ))
	}
	if !needStop {
		o.forbid(fmt.Sprintf("with type %q", typ), "stop_price")
	}
}

func stockOrderRules(args map[string]any) (map[string]any, error) {
	o := newOrderArgs(args)
	o.required("symbol")
	o.choice("side", "", sides...)
	if !o.has("side") {
		o.fail(badArg("side", "is required"))
	}
	typ := o.choice("type", "market", "market", "limit", "stop", "stop_limit", "trailing_stop")
	o.choice("time_in_force", "day", "day", "gtc", "opg", "cls", "ioc", "fok")
	o.sizeRules(typ)
	o.priceRules(typ)

	tp, tpc := o.decimal("trail_price", "positive"), o.decimal("trail_percent", "positive")
	if typ == "trailing_stop" {
		if (tp == "") == (tpc == "") && o.err == nil {
			o.fail(badArg("trail_price", "or trail_percent is required for a trailing stop, but not both"))
		}
	} else {
		o.forbid(fmt.Sprintf("with type %q", typ), "trail_price", "trail_percent")
	}

	class := o.choice("order_class", "", "simple", "bracket", "oco", "oto")
	take := o.decimal("take_profit_limit_price", "positive")
	slStop := o.decimal("stop_loss_stop_price", "positive")
	o.decimal("stop_loss_limit_price", "positive")
	if o.has("stop_loss_limit_price") && !o.has("stop_loss_stop_price") {
		o.fail(badArg("stop_loss_limit_price", "needs stop_loss_stop_price"))
	}
	if class == "simple" && (take != "" || slStop != "") {
		o.fail(badArg("order_class", `"simple" cannot have take-profit or stop-loss legs`))
	}
	if class == "" && (take != "" || slStop != "") {
		// As the handler would, but here, so the prompt says so too.
		o.out["order_class"] = "bracket"
	}
	return o.done()
}

func cryptoOrderRules(args map[string]any) (map[string]any, error) {
	o := newOrderArgs(args)
	o.required("symbol")
	o.choice("side", "", sides...)
	if !o.has("side") {
		o.fail(badArg("side", "is required"))
	}
	typ := o.choice("type", "market", "market", "limit", "stop_limit")
	o.choice("time_in_force", "gtc", "gtc", "ioc")
	o.sizeRules(typ)
	o.priceRules(typ)
	return o.done()
}

var positionIntents = []string{"buy_to_open", "buy_to_close", "sell_to_open", "sell_to_close"}

var legSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"symbol": map[string]any{"type": "string"}, "ratio_qty": map[string]any{"type": []any{"string", "number"}},
		"side": map[string]any{"type": "string"}, "position_intent": map[string]any{"type": "string"},
	},
}

func optionOrderRules(args map[string]any) (map[string]any, error) {
	o := newOrderArgs(args)
	if !o.has("qty") {
		o.fail(badArg("qty", "is required"))
	}
	o.decimal("qty", "positive")
	class := o.choice("order_class", "", "simple", "mleg")
	multi := o.has("legs") || class == "mleg"
	o.choice("time_in_force", "day", "day", "gtc")
	o.choice("position_intent", "", positionIntents...)

	if !multi {
		typ := o.choice("type", "market", "market", "limit", "stop", "stop_limit")
		o.required("symbol")
		o.choice("side", "", sides...)
		if !o.has("side") {
			o.fail(badArg("side", "is required for a single-leg order"))
		}
		o.priceRules(typ)
		return o.done()
	}

	typ := o.choice("type", "market", "market", "limit")
	if class == "simple" {
		o.fail(badArg("order_class", `must be "mleg" when legs are given`))
	}
	o.out["order_class"] = "mleg"
	o.forbid("on a multi-leg order (set them on each leg)", "symbol", "side")
	o.forbid("on a multi-leg order", "stop_price")
	// A multi-leg limit is a net price: negative is a credit.
	o.decimal("limit_price", "any")
	if typ == "limit" && !o.has("limit_price") {
		o.fail(badArg("limit_price", `is required for type "limit"`))
	}
	if typ == "market" {
		o.forbid(`with type "market" (did you mean type "limit"?)`, "limit_price")
	}

	legs, _ := o.in["legs"].([]any)
	if len(legs) == 0 {
		o.fail(badArg("legs", "must list at least one leg"))
	}
	if len(legs) > 4 {
		o.fail(badArg("legs", "can have at most 4 legs"))
	}
	out := make([]any, len(legs))
	for i, l := range legs {
		leg, ok := l.(map[string]any)
		if !ok {
			o.fail(badArg(fmt.Sprintf("legs[%d]", i), "must be an object"))
			continue
		}
		prefix := fmt.Sprintf("legs[%d].", i)
		if err := checkObject(prefix, legSchema, leg); err != nil {
			o.fail(err.(*argError))
			continue
		}
		lo := newOrderArgs(leg)
		lo.required("symbol")
		if !lo.has("ratio_qty") {
			lo.fail(badArg("ratio_qty", "is required"))
		}
		lo.decimal("ratio_qty", "positive")
		lo.choice("side", "", sides...)
		lo.choice("position_intent", "", positionIntents...)
		if lo.err != nil {
			e := lo.err.(*argError)
			o.fail(badArg(prefix+e.Field, "%s", e.Reason))
			continue
		}
		out[i] = lo.out
	}
	if o.err == nil {
		o.out["legs"] = out
	}
	return o.done()
}

// closePositionRules keeps a symbol-only call a full close, as upstream, but
// never treats a size that is present and unusable as absent.
func closePositionRules(args map[string]any) (map[string]any, error) {
	o := newOrderArgs(args)
	o.required("symbol_or_asset_id")
	o.decimal("qty", "positive")
	if pct := o.decimal("percentage", "positive"); pct != "" {
		if f, err := strconv.ParseFloat(pct, 64); err == nil && f > 100 {
			o.fail(badArg("percentage", "must be at most 100"))
		}
	}
	if o.has("qty") && o.has("percentage") {
		o.fail(badArg("percentage", "cannot be combined with qty; give one of them"))
	}
	return o.done()
}

func replaceOrderRules(args map[string]any) (map[string]any, error) {
	o := newOrderArgs(args)
	o.required("order_id")
	for _, k := range []string{"qty", "limit_price", "stop_price", "trail"} {
		o.decimal(k, "positive")
	}
	return o.done()
}
