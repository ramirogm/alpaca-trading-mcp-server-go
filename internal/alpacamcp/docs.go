package alpacamcp

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Documentation tools proxy a fixed set of tools on Alpaca's ReadMe MCP
// server.

const (
	toolSearchAlpacaDocs       = "search_alpaca_docs"
	toolFetchAlpacaDoc         = "fetch_alpaca_doc"
	toolSearchAlpacaAPISpecs   = "search_alpaca_api_specs"
	toolListAlpacaAPIEndpoints = "list_alpaca_api_endpoints"
	toolGetAlpacaEndpointDocs  = "get_alpaca_endpoint_docs"

	// DefaultReadMeMCPURL is Alpaca's documentation MCP server, pinned to the
	// US project.
	DefaultReadMeMCPURL = "https://docs.alpaca.markets/mcp?project=us"

	readmeFallbackMessage = "ReadMe MCP lookup failed. Use Alpaca's public docs and LLM indexes as the fallback source."
	defaultSpecTitle      = "Trading API"
	readmeCallTimeout     = 30 * time.Second
)

var readmeFallbackURLs = []string{
	"https://docs.alpaca.markets/us/reference/api-references",
	"https://docs.alpaca.markets/llms.txt",
	"https://alpaca.markets/llms-full.txt",
}

// allowedSpecTitles are the API specs the docs tools may search. The Broker
// API is deliberately excluded.
var allowedSpecTitles = []string{"Trading API", "Market Data API", "Authentication API"}

// ReadMe may append a qualifier to spec titles, e.g. "Trading API (reference)".
var specTitleQualifier = regexp.MustCompile(`\s*\([^)]*\)\s*$`)

var readmeDocToolNames = map[string]bool{
	toolSearchAlpacaDocs:       true,
	toolFetchAlpacaDoc:         true,
	toolSearchAlpacaAPISpecs:   true,
	toolListAlpacaAPIEndpoints: true,
	toolGetAlpacaEndpointDocs:  true,
}

// DocsCaller calls a tool on the upstream documentation MCP server.
type DocsCaller interface {
	CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error)
}

// ReadMeCaller connects to a remote MCP server over streamable HTTP for each
// call.
type ReadMeCaller struct {
	URL        string
	HTTPClient *http.Client
}

// CallTool implements DocsCaller.
func (c *ReadMeCaller) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, readmeCallTimeout)
	defer cancel()
	endpoint := c.URL
	if endpoint == "" {
		endpoint = DefaultReadMeMCPURL
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "alpaca-mcp-server-go", Version: Version}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           c.HTTPClient,
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		return nil, err
	}
	defer cs.Close()
	return cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
}

func readmeError(message string, extra ...any) map[string]any {
	extra = append(extra, "fallback", map[string]any{
		"message": readmeFallbackMessage,
		"urls":    append([]string(nil), readmeFallbackURLs...),
	})
	return errorPayload(message, extra...)
}

func normalizeSpecTitle(title string) (string, bool) {
	base := specTitleQualifier.ReplaceAllString(title, "")
	for _, allowed := range allowedSpecTitles {
		if strings.EqualFold(base, allowed) {
			return allowed, true
		}
	}
	return "", false
}

func unsupportedSpecTitle(title string) map[string]any {
	return errorPayload("Unsupported Alpaca API spec title: " + title + ". Use one of: " +
		strings.Join(allowedSpecTitles, ", ") + ".")
}

// normalizeToolResult turns an upstream result into an object payload.
func normalizeToolResult(res *mcp.CallToolResult) map[string]any {
	if res.StructuredContent != nil {
		if m, ok := res.StructuredContent.(map[string]any); ok {
			return m
		}
		return map[string]any{"result": res.StructuredContent}
	}
	blocks := []any{}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parsed, err := decodeJSON([]byte(tc.Text))
			if err != nil {
				blocks = append(blocks, map[string]any{"type": "text", "text": tc.Text})
				continue
			}
			if m, ok := parsed.(map[string]any); ok {
				return m
			}
			return map[string]any{"result": parsed}
		}
		var m any
		if b, err := json.Marshal(c); err == nil && json.Unmarshal(b, &m) == nil {
			blocks = append(blocks, m)
		}
	}
	return map[string]any{"content": blocks}
}

func callReadme(ctx context.Context, caller DocsCaller, tool string, args map[string]any) (map[string]any, bool) {
	clean := map[string]any{}
	for k, v := range args {
		if v != nil {
			clean[k] = v
		}
	}
	res, err := caller.CallTool(ctx, tool, clean)
	if err != nil {
		return readmeError("ReadMe MCP error: " + err.Error()), true
	}
	normalized := normalizeToolResult(res)
	if res.IsError || normalized["isError"] == true {
		return readmeError("ReadMe MCP error", "detail", normalized), true
	}
	return normalized, false
}

// allowedSpecGroups keeps only endpoint groups from allowed specs, with
// normalized titles.
func allowedSpecGroups(groups []any) []any {
	out := []any{}
	for _, g := range groups {
		m, ok := g.(map[string]any)
		if !ok {
			continue
		}
		title, _ := m["title"].(string)
		norm, ok := normalizeSpecTitle(title)
		if !ok {
			continue
		}
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		cp["title"] = norm
		out = append(out, cp)
	}
	return out
}

func docsAnnotations(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: ptr(false),
		OpenWorldHint:   ptr(true),
	}
}

func registerDocsTools(s *mcp.Server, caller DocsCaller) {
	addTool(s, &mcp.Tool{
		Name: toolSearchAlpacaDocs,
		Description: "Search Alpaca documentation pages and guides. Use for conceptual " +
			"or product questions about setup, account rules, funding, " +
			"trading, market data, events, or FAQs. Read-only; not for exact " +
			"API method/path lookup; prefer search_alpaca_api_specs for " +
			"endpoint, parameter, or schema questions.",
		Annotations: docsAnnotations("Search Alpaca Docs"),
		InputSchema: objectSchema([]string{"query"}, schema{"query": stringProp("Search query.")}),
	}, func(ctx context.Context, args map[string]any) (any, bool) {
		r := &argReader{args: args}
		q := r.requiredStr("query")
		if r.err != nil {
			return errorPayload(r.err.Error()), true
		}
		return callReadme(ctx, caller, "search", map[string]any{"query": q})
	})

	addTool(s, &mcp.Tool{
		Name: toolFetchAlpacaDoc,
		Description: "Fetch one Alpaca ReadMe documentation page by page ID. Use after " +
			"search_alpaca_docs returns a relevant page ID, or when a page ID " +
			"is already known. Read-only; not for API endpoint lookup by " +
			"method and path.",
		Annotations: docsAnnotations("Fetch Alpaca Doc"),
		InputSchema: objectSchema([]string{"id"}, schema{"id": stringProp("ReadMe page ID.")}),
	}, func(ctx context.Context, args map[string]any) (any, bool) {
		r := &argReader{args: args}
		id := r.requiredStr("id")
		if r.err != nil {
			return errorPayload(r.err.Error()), true
		}
		return callReadme(ctx, caller, "fetch", map[string]any{"id": id})
	})

	addTool(s, &mcp.Tool{
		Name: toolSearchAlpacaAPISpecs,
		Description: "Search Alpaca API reference endpoints by topic, operation, path " +
			"fragment, parameter, or schema term. Use when the exact method " +
			"and path are unknown. Read-only; does not execute endpoints; " +
			"searches Trading API, Market Data API, and Authentication API " +
			"only; excludes Broker API. Use `query`; do not use `pattern`.",
		Annotations: docsAnnotations("Search Alpaca API Specs"),
		InputSchema: objectSchema([]string{"query"}, schema{"query": stringProp("Search term.")}),
	}, func(ctx context.Context, args map[string]any) (any, bool) {
		r := &argReader{args: args}
		q := r.requiredStr("query")
		if r.err != nil {
			return errorPayload(r.err.Error()), true
		}
		result, isErr := callReadme(ctx, caller, "search-endpoints", map[string]any{"pattern": q})
		if isErr {
			return result, true
		}
		groups, ok := result["result"].([]any)
		if !ok {
			return result, false
		}
		return map[string]any{"query": q, "specs": allowedSpecGroups(groups)}, false
	})

	titleProp := stringPropDefault(`API spec title: "Trading API", "Market Data API", or "Authentication API".`, defaultSpecTitle)

	addTool(s, &mcp.Tool{
		Name: toolListAlpacaAPIEndpoints,
		Description: "List endpoints for one allowed Alpaca OpenAPI spec. Use when " +
			"browsing the available endpoint inventory for Trading API, " +
			"Market Data API, or Authentication API before narrowing to a " +
			"specific endpoint. Read-only; excludes Broker API; prefer " +
			"search_alpaca_api_specs for targeted lookup.",
		Annotations: docsAnnotations("List Alpaca API Endpoints"),
		InputSchema: objectSchema(nil, schema{"title": titleProp}),
	}, func(ctx context.Context, args map[string]any) (any, bool) {
		r := &argReader{args: args}
		title := r.strDefault("title", defaultSpecTitle)
		if r.err != nil {
			return errorPayload(r.err.Error()), true
		}
		norm, ok := normalizeSpecTitle(title)
		if !ok {
			return unsupportedSpecTitle(title), true
		}
		return callReadme(ctx, caller, "list-endpoints", map[string]any{"title": norm})
	})

	addTool(s, &mcp.Tool{
		Name: toolGetAlpacaEndpointDocs,
		Description: "Fetch reference docs for one exact Alpaca API endpoint by method " +
			"and path. Use when the endpoint is already resolved and details " +
			"such as parameters, request shape, responses, or examples are " +
			"needed. Read-only; does not execute the endpoint; excludes " +
			"Broker API.",
		Annotations: docsAnnotations("Get Alpaca Endpoint Docs"),
		InputSchema: objectSchema([]string{"path", "method"}, schema{
			"path":   stringProp(`Endpoint path, e.g. "/v2/orders".`),
			"method": stringProp(`HTTP method, e.g. "GET".`),
			"title":  titleProp,
		}),
	}, func(ctx context.Context, args map[string]any) (any, bool) {
		r := &argReader{args: args}
		path := r.requiredStr("path")
		method := r.requiredStr("method")
		title := r.strDefault("title", defaultSpecTitle)
		if r.err != nil {
			return errorPayload(r.err.Error()), true
		}
		norm, ok := normalizeSpecTitle(title)
		if !ok {
			return unsupportedSpecTitle(title), true
		}
		return callReadme(ctx, caller, "get-endpoint", map[string]any{
			"path": path, "method": strings.ToUpper(method), "title": norm,
		})
	})
}
