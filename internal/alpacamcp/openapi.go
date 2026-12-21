package alpacamcp

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed specs/*.json
var specFS embed.FS

// specFiles maps spec names to their embedded file names.
var specFiles = map[string]string{
	SpecTrading:    "specs/trading-api.json",
	SpecMarketData: "specs/market-data-api.json",
}

// LoadSpec returns an embedded OpenAPI document with vendor extensions
// removed.
func LoadSpec(name string) (map[string]any, error) {
	file, ok := specFiles[name]
	if !ok {
		return nil, fmt.Errorf("unknown spec %q", name)
	}
	data, err := specFS.ReadFile(file)
	if err != nil {
		return nil, err
	}
	v, err := decodeJSON(data)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", file, err)
	}
	doc, ok := StripVendorExtensions(v).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: top level is not an object", file)
	}
	return doc, nil
}

// Fields whose values are literal data, and fields whose keys are names
// rather than OpenAPI keywords. Neither has its keys inspected for "x-".
var (
	openAPILiteralFields  = map[string]bool{"default": true, "example": true, "examples": true}
	openAPINamedMapFields = map[string]bool{"properties": true, "schemas": true}
)

// StripVendorExtensions removes "x-" extension keys without dropping schema
// data whose name happens to start with "x-" (a property called "x-foo", or
// an example value).
func StripVendorExtensions(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			switch {
			case strings.HasPrefix(k, "x-"):
				continue
			case openAPILiteralFields[k]:
				out[k] = item
			case openAPINamedMapFields[k]:
				if named, ok := item.(map[string]any); ok {
					m := make(map[string]any, len(named))
					for name, entry := range named {
						m[name] = StripVendorExtensions(entry)
					}
					out[k] = m
				} else {
					out[k] = StripVendorExtensions(item)
				}
			default:
				out[k] = StripVendorExtensions(item)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = StripVendorExtensions(item)
		}
		return out
	default:
		return v
	}
}

// Operation is one OpenAPI operation, located by operationId.
type Operation struct {
	ID     string
	Method string
	Path   string
	Op     map[string]any
	// PathParams are parameters declared on the path item, shared by all of
	// its operations.
	PathParams []any
}

var httpMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// Operations indexes a spec's operations by operationId.
func Operations(doc map[string]any) map[string]Operation {
	out := map[string]Operation{}
	paths, _ := doc["paths"].(map[string]any)
	for path, rawItem := range paths {
		item, _ := rawItem.(map[string]any)
		shared, _ := item["parameters"].([]any)
		for _, m := range httpMethods {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			id, _ := op["operationId"].(string)
			if id == "" {
				continue
			}
			out[id] = Operation{ID: id, Method: strings.ToUpper(m), Path: path, Op: op, PathParams: shared}
		}
	}
	return out
}

// resolver resolves local JSON references within one OpenAPI document.
type resolver struct{ doc map[string]any }

func (r resolver) lookup(ref string) (map[string]any, error) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("unsupported $ref %q", ref)
	}
	var cur any = r.doc
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("$ref %q does not resolve", ref)
		}
		if cur, ok = m[part]; !ok {
			return nil, fmt.Errorf("$ref %q does not resolve", ref)
		}
	}
	m, ok := cur.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("$ref %q is not an object", ref)
	}
	return m, nil
}

// deref follows a chain of $ref objects (for parameters and request bodies).
func (r resolver) deref(v any) (map[string]any, error) {
	m, _ := v.(map[string]any)
	for i := 0; m != nil && i < 32; i++ {
		ref, ok := m["$ref"].(string)
		if !ok {
			return m, nil
		}
		next, err := r.lookup(ref)
		if err != nil {
			return nil, err
		}
		m = next
	}
	if m == nil {
		return nil, fmt.Errorf("expected an object, got %T", v)
	}
	return nil, fmt.Errorf("$ref chain too deep")
}

// schemaDropKeys are OpenAPI-only keywords removed from tool input schemas.
var schemaDropKeys = map[string]bool{"example": true, "xml": true, "externalDocs": true, "discriminator": true}

// inline returns a copy of schema with every local $ref replaced by its
// target, so the result is a self-contained JSON Schema. Recursive references
// are cut off and replaced with an unconstrained schema.
func (r resolver) inline(v any, seen map[string]bool) any {
	switch t := v.(type) {
	case map[string]any:
		if ref, ok := t["$ref"].(string); ok {
			if seen[ref] {
				return map[string]any{"description": "(recursive structure)"}
			}
			target, err := r.lookup(ref)
			if err != nil {
				return map[string]any{}
			}
			seen[ref] = true
			resolved, _ := r.inline(target, seen).(map[string]any)
			delete(seen, ref)
			// OpenAPI 3.1 allows siblings next to $ref; they take precedence.
			out := make(map[string]any, len(resolved)+len(t))
			for k, val := range resolved {
				out[k] = val
			}
			for k, val := range t {
				if k != "$ref" && !schemaDropKeys[k] {
					out[k] = r.inline(val, seen)
				}
			}
			return out
		}
		out := make(map[string]any, len(t))
		for k, val := range t {
			switch {
			case schemaDropKeys[k]:
			case openAPILiteralFields[k]:
				out[k] = val
			case k == "properties":
				if props, ok := val.(map[string]any); ok {
					m := make(map[string]any, len(props))
					for name, p := range props {
						m[name] = r.inline(p, seen)
					}
					out[k] = m
				}
			default:
				out[k] = r.inline(val, seen)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = r.inline(item, seen)
		}
		return out
	default:
		return v
	}
}

// genParam is one path, query or header parameter of a generated tool.
type genParam struct {
	Name     string // name in the HTTP request
	Arg      string // name of the tool argument
	In       string // "path", "query" or "header"
	Required bool
	IsArray  bool
	Explode  bool
}

// genTool is a tool generated from one OpenAPI operation.
type genTool struct {
	def    ToolDefinition
	op     Operation
	params []genParam
	// bodyArgs maps tool argument names to request-body property names.
	bodyArgs map[string]string
	// rawBodyArg is set when the request body is not an object with
	// properties; the whole body is then passed in this argument.
	rawBodyArg   string
	bodyRequired []string
	schema       map[string]any
	client       *apiClient
}

// buildGenTool translates an OpenAPI operation into a tool definition: path,
// query and header parameters become arguments, and the properties of a JSON
// request body are flattened into further arguments.
func buildGenTool(doc map[string]any, op Operation, def ToolDefinition, client *apiClient) (*genTool, error) {
	r := resolver{doc: doc}
	t := &genTool{def: def, op: op, client: client, bodyArgs: map[string]string{}}
	props := map[string]any{}
	var required []string

	// Operation-level parameters override path-level ones with the same
	// name and location.
	type key struct{ name, in string }
	var order []key
	byKey := map[key]map[string]any{}
	for _, list := range [][]any{op.PathParams, asSlice(op.Op["parameters"])} {
		for _, raw := range list {
			p, err := r.deref(raw)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", op.ID, err)
			}
			k := key{str(p["name"]), str(p["in"])}
			if _, dup := byKey[k]; !dup {
				order = append(order, k)
			}
			byKey[k] = p
		}
	}
	for _, k := range order {
		p := byKey[k]
		if k.in != "path" && k.in != "query" && k.in != "header" {
			continue // cookies are not supported
		}
		schema, _ := r.inline(p["schema"], map[string]bool{}).(map[string]any)
		if schema == nil {
			schema = map[string]any{"type": "string"}
		}
		if d := str(p["description"]); d != "" {
			schema["description"] = d
		}
		arg := k.name
		if _, clash := props[arg]; clash {
			arg = k.name + "_" + k.in
		}
		gp := genParam{Name: k.name, Arg: arg, In: k.in, Required: k.in == "path" || p["required"] == true}
		if typeIncludes(schema, "array") {
			gp.IsArray = true
			// OpenAPI default for query parameters is style=form, explode=true.
			gp.Explode = true
			if e, ok := p["explode"].(bool); ok {
				gp.Explode = e
			}
		}
		props[arg] = schema
		if gp.Required {
			required = append(required, arg)
		}
		t.params = append(t.params, gp)
	}

	if rb, ok := op.Op["requestBody"]; ok {
		body, err := r.deref(rb)
		if err != nil {
			return nil, fmt.Errorf("%s: request body: %w", op.ID, err)
		}
		bodyRequired := body["required"] == true
		content, _ := body["content"].(map[string]any)
		media, _ := content["application/json"].(map[string]any)
		schema, _ := r.inline(media["schema"], map[string]bool{}).(map[string]any)
		bodyProps, _ := schema["properties"].(map[string]any)
		if len(bodyProps) > 0 {
			reqSet := map[string]bool{}
			for _, n := range asSlice(schema["required"]) {
				reqSet[str(n)] = true
			}
			names := make([]string, 0, len(bodyProps))
			for n := range bodyProps {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				ps, _ := bodyProps[n].(map[string]any)
				if ps != nil && ps["readOnly"] == true {
					continue
				}
				arg := n
				if _, clash := props[arg]; clash {
					arg = n + "_body"
				}
				props[arg] = bodyProps[n]
				t.bodyArgs[arg] = n
				if reqSet[n] {
					t.bodyRequired = append(t.bodyRequired, arg)
					if bodyRequired {
						required = append(required, arg)
					}
				}
			}
		} else if schema != nil {
			t.rawBodyArg = "body"
			if d := str(body["description"]); d != "" && schema["description"] == nil {
				schema["description"] = d
			}
			props[t.rawBodyArg] = schema
			if bodyRequired {
				required = append(required, t.rawBodyArg)
			}
		}
	}

	t.schema = map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		t.schema["required"] = required
	}
	return t, nil
}

// mcpTool returns the MCP tool definition.
func (t *genTool) mcpTool() (*mcp.Tool, error) {
	a, err := policyFor(t.def.Name, t.op.Method, titleFromName(t.def.Name))
	if err != nil {
		return nil, err
	}
	return &mcp.Tool{
		Name:        t.def.Name,
		Description: t.def.Description,
		InputSchema: t.schema,
		Annotations: a,
	}, nil
}

// call executes the operation with the given arguments.
func (t *genTool) call(ctx context.Context, args map[string]any) (any, bool) {
	var missing []string
	for _, p := range t.params {
		if p.Required && isMissing(args[p.Arg]) {
			missing = append(missing, p.Arg)
		}
	}
	if req, ok := t.schema["required"].([]string); ok {
		for _, a := range req {
			if _, isBody := t.bodyArgs[a]; (isBody || a == t.rawBodyArg) && isMissing(args[a]) {
				missing = append(missing, a)
			}
		}
	}
	if len(missing) > 0 {
		return errorPayload("missing required argument(s): " + strings.Join(missing, ", ")), true
	}

	path := t.op.Path
	query := url.Values{}
	headers := map[string]string{}
	for _, p := range t.params {
		v, ok := args[p.Arg]
		if !ok || v == nil {
			continue
		}
		switch p.In {
		case "path":
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(scalarString(v)))
		case "query":
			if list, ok := v.([]any); ok && p.IsArray {
				if p.Explode {
					for _, item := range list {
						query.Add(p.Name, scalarString(item))
					}
				} else {
					parts := make([]string, len(list))
					for i, item := range list {
						parts[i] = scalarString(item)
					}
					query.Set(p.Name, strings.Join(parts, ","))
				}
			} else {
				query.Set(p.Name, scalarString(v))
			}
		case "header":
			headers[p.Name] = scalarString(v)
		}
	}

	var body any
	if t.rawBodyArg != "" {
		body = args[t.rawBodyArg]
	} else if t.op.Op["requestBody"] != nil {
		m := map[string]any{}
		for arg, name := range t.bodyArgs {
			if v, ok := args[arg]; ok && v != nil {
				m[name] = v
			}
		}
		if len(m) > 0 || t.op.Method == http.MethodPost || t.op.Method == http.MethodPut || t.op.Method == http.MethodPatch {
			body = m
		}
	}

	resp, err := t.client.do(ctx, t.op.Method, path, query, body, headers)
	if p, write := writePolicies[t.def.Name]; write {
		return t.writeResult(p, resp, err)
	}
	if err != nil {
		if isTimeout(err) {
			return errorPayload("Request timed out waiting for Alpaca's response.", "timeout", true), true
		}
		return errorPayload("HTTP transport error: " + err.Error()), true
	}
	if resp.Status >= 400 {
		return apiErrorPayload(fmt.Sprintf("Alpaca API returned HTTP %d", resp.Status), resp), true
	}
	return successPayload(resp), false
}

// writeResult reads the answer to a call that changes something, keeping
// apart a refusal, an accepted request and one whose effect is not known.
func (t *genTool) writeResult(p toolPolicy, resp *apiResponse, err error) (any, bool) {
	const what = "The request"
	if err != nil {
		return writeTransportError(err, what, p.Check), true
	}
	if resp.Status >= 400 {
		return writeHTTPError(resp, fmt.Sprintf("Alpaca API returned HTTP %d", resp.Status), what, p.Check), true
	}
	if k, ok := batchTools[t.def.Name]; ok {
		return interpretBatch(k, resp)
	}
	return outcomeResult{payload: successPayload(resp), outcome: OutcomeAccepted}, false
}

// titleFromName turns "get_account_info" into "Get Account Info".
func titleFromName(name string) string {
	words := strings.Split(name, "_")
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

func typeIncludes(schema map[string]any, typ string) bool {
	switch t := schema["type"].(type) {
	case string:
		return t == typ
	case []any:
		for _, x := range t {
			if x == typ {
				return true
			}
		}
	}
	return false
}

// scalarString renders a JSON value for use in a URL or header.
func scalarString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	case nil:
		return ""
	case []any:
		parts := make([]string, len(t))
		for i, item := range t {
			parts[i] = scalarString(item)
		}
		return strings.Join(parts, ",")
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

func isMissing(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && s == ""
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func ptr[T any](v T) *T { return &v }
