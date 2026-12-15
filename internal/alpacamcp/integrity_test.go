package alpacamcp

import (
	"reflect"
	"testing"
)

// These tests keep toolsets.go, registry.go and the bundled specs consistent.
// They need no network and need no edits when the specs are re-synced.

func TestEveryToolsetOperationExistsInItsSpec(t *testing.T) {
	ops := map[string]map[string]Operation{}
	for _, spec := range []string{SpecTrading, SpecMarketData} {
		doc, err := LoadSpec(spec)
		if err != nil {
			t.Fatal(err)
		}
		ops[spec] = Operations(doc)
	}
	for name, ts := range Toolsets {
		if _, ok := ops[ts.Spec]; !ok {
			t.Errorf("toolset %s: unknown spec %q", name, ts.Spec)
			continue
		}
		for _, id := range ts.Operations {
			if _, ok := ops[ts.Spec][id]; !ok {
				t.Errorf("toolset %s: operation %q not found in %s spec", name, id, ts.Spec)
			}
		}
	}
	for id := range OverrideOperationIDs {
		found := false
		for _, m := range ops {
			if _, ok := m[id]; ok {
				found = true
			}
		}
		if !found {
			t.Errorf("override operation %q not found in any spec", id)
		}
	}
}

func TestEveryToolsetOperationHasToolDefinition(t *testing.T) {
	for name, ts := range Toolsets {
		for _, id := range ts.Operations {
			if _, ok := Tools[id]; !ok {
				t.Errorf("toolset %s: operation %q has no entry in Tools", name, id)
			}
		}
	}
}

func TestEveryToolDefinitionIsInAToolset(t *testing.T) {
	inToolset := map[string]bool{}
	for _, ts := range Toolsets {
		for _, id := range ts.Operations {
			inToolset[id] = true
		}
	}
	for id := range Tools {
		if !inToolset[id] {
			t.Errorf("Tools[%q] is not in any toolset", id)
		}
	}
}

func TestToolNamesAreUniqueAndDescribed(t *testing.T) {
	seen := map[string]string{}
	for id, d := range Tools {
		if d.Name == "" || d.Description == "" {
			t.Errorf("Tools[%q] has an empty name or description", id)
		}
		if prev, dup := seen[d.Name]; dup {
			t.Errorf("tool name %q used by %q and %q", d.Name, prev, id)
		}
		seen[d.Name] = id
	}
	for name := range readmeDocToolNames {
		if _, dup := seen[name]; dup {
			t.Errorf("docs tool name %q clashes with a generated tool", name)
		}
	}
}

func TestOperationsAppearInOneToolsetOnly(t *testing.T) {
	where := map[string]string{}
	for name, ts := range Toolsets {
		for _, id := range ts.Operations {
			if prev, dup := where[id]; dup {
				t.Errorf("operation %q is in toolsets %s and %s", id, prev, name)
			}
			where[id] = name
		}
	}
}

func TestStripVendorExtensions(t *testing.T) {
	in := map[string]any{
		"x-readme": map[string]any{"a": 1},
		"paths": map[string]any{
			"/v2/x": map[string]any{
				"get": map[string]any{"x-internal": true, "operationId": "op"},
			},
		},
		"components": map[string]any{
			"schemas": map[string]any{
				"x-named-schema": map[string]any{
					"type":       "object",
					"x-hidden":   true,
					"properties": map[string]any{"x-field": map[string]any{"type": "string", "x-meta": 1}},
					"default":    map[string]any{"x-kept": "literal"},
				},
			},
		},
	}
	want := map[string]any{
		"paths": map[string]any{
			"/v2/x": map[string]any{"get": map[string]any{"operationId": "op"}},
		},
		"components": map[string]any{
			"schemas": map[string]any{
				"x-named-schema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"x-field": map[string]any{"type": "string"}},
					"default":    map[string]any{"x-kept": "literal"},
				},
			},
		},
	}
	if got := StripVendorExtensions(in); !reflect.DeepEqual(got, want) {
		t.Errorf("StripVendorExtensions:\n got %#v\nwant %#v", got, want)
	}
}

func TestGeneratedSchemasAreSelfContained(t *testing.T) {
	for _, spec := range []string{SpecTrading, SpecMarketData} {
		doc, err := LoadSpec(spec)
		if err != nil {
			t.Fatal(err)
		}
		ops := Operations(doc)
		for _, ts := range Toolsets {
			if ts.Spec != spec {
				continue
			}
			for _, id := range ts.Operations {
				if OverrideOperationIDs[id] {
					continue
				}
				gt, err := buildGenTool(doc, ops[id], Tools[id], nil)
				if err != nil {
					t.Fatalf("%s: %v", id, err)
				}
				if hasRef(gt.schema) {
					t.Errorf("%s: input schema still contains $ref", id)
				}
			}
		}
	}
}

func hasRef(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		if _, ok := t["$ref"]; ok {
			return true
		}
		for _, x := range t {
			if hasRef(x) {
				return true
			}
		}
	case []any:
		for _, x := range t {
			if hasRef(x) {
				return true
			}
		}
	}
	return false
}
