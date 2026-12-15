package alpacamcp

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Schema helpers for the hand-written tools. Schemas are plain maps so they
// marshal exactly as written.

type schema = map[string]any

func objectSchema(required []string, props schema) schema {
	s := schema{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func stringProp(desc string) schema { return schema{"type": "string", "description": desc} }

func stringPropDefault(desc, def string) schema {
	return schema{"type": "string", "description": desc, "default": def}
}

// decimalProp accepts a decimal as a string (preferred, as Alpaca expects) or
// a JSON number.
func decimalProp(desc string) schema {
	return schema{"type": []string{"string", "number"}, "description": desc}
}

func intPropDefault(desc string, def int) schema {
	return schema{"type": "integer", "description": desc, "default": def}
}

func boolPropDefault(desc string, def bool) schema {
	return schema{"type": "boolean", "description": desc, "default": def}
}

// argReader reads typed tool arguments, remembering the first error.
type argReader struct {
	args map[string]any
	err  error
}

func (r *argReader) fail(format string, a ...any) {
	if r.err == nil {
		r.err = fmt.Errorf(format, a...)
	}
}

func (r *argReader) present(key string) bool {
	v, ok := r.args[key]
	return ok && v != nil
}

// str returns a string argument, or "" when it is absent.
func (r *argReader) str(key string) string {
	v, ok := r.args[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		r.fail("argument %q must be a string", key)
	}
	return s
}

func (r *argReader) strDefault(key, def string) string {
	if s := r.str(key); s != "" {
		return s
	}
	return def
}

// requiredStr returns a string argument that must be present and non-empty.
func (r *argReader) requiredStr(key string) string {
	s := r.str(key)
	if s == "" {
		r.fail("argument %q is required", key)
	}
	return s
}

// decimal returns a decimal argument given as a string or number, as a
// string, or "" when absent.
func (r *argReader) decimal(key string) string {
	v, ok := r.args[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	default:
		r.fail("argument %q must be a decimal string or number", key)
		return ""
	}
}

// intPtr returns an integer argument, or nil when absent.
func (r *argReader) intPtr(key string) *int {
	v, ok := r.args[key]
	if !ok || v == nil {
		return nil
	}
	var f float64
	switch t := v.(type) {
	case float64:
		f = t
	case json.Number:
		var err error
		if f, err = t.Float64(); err != nil {
			r.fail("argument %q must be an integer", key)
			return nil
		}
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		if err != nil {
			r.fail("argument %q must be an integer", key)
			return nil
		}
		return &n
	default:
		r.fail("argument %q must be an integer", key)
		return nil
	}
	if f != math.Trunc(f) || math.Abs(f) > 1e15 {
		r.fail("argument %q must be an integer", key)
		return nil
	}
	n := int(f)
	return &n
}

func (r *argReader) intDefault(key string, def int) int {
	if p := r.intPtr(key); p != nil {
		return *p
	}
	return def
}

func (r *argReader) boolean(key string) bool {
	v, ok := r.args[key]
	if !ok || v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(t))
		if err != nil {
			r.fail("argument %q must be a boolean", key)
		}
		return b
	default:
		r.fail("argument %q must be a boolean", key)
		return false
	}
}

func (r *argReader) object(key string) map[string]any {
	v, ok := r.args[key]
	if !ok || v == nil {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		r.fail("argument %q must be an object", key)
	}
	return m
}

func (r *argReader) objectList(key string) []map[string]any {
	v, ok := r.args[key]
	if !ok || v == nil {
		return nil
	}
	list, ok := v.([]any)
	if !ok {
		r.fail("argument %q must be an array of objects", key)
		return nil
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			r.fail("argument %q must be an array of objects", key)
			return nil
		}
		out = append(out, m)
	}
	return out
}
