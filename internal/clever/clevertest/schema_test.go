package clevertest_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

// specFile is the filtered OpenAPI file package clever is generated from; the
// fake's answers must satisfy its response schemas.
const specFile = "../openapi.filtered.json"

// schemaChecker validates JSON values against the response schemas of the spec:
// required properties, JSON types and enum values.
type schemaChecker struct {
	paths      map[string]map[string]json.RawMessage
	components struct {
		Schemas map[string]map[string]any `json:"schemas"`
	}
}

func newSchemaChecker(t *testing.T) *schemaChecker {
	t.Helper()

	data, err := os.ReadFile(specFile)
	if err != nil {
		t.Fatal(err)
	}

	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}

	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}

	sc := &schemaChecker{paths: doc.Paths}
	sc.components.Schemas = doc.Components.Schemas

	return sc
}

// check validates v against the response schema of method specPath for status.
func (sc *schemaChecker) check(t *testing.T, method, specPath, status string, v any) {
	t.Helper()

	raw, ok := sc.paths[specPath][strings.ToLower(method)]
	if !ok {
		t.Fatalf("spec has no %s %s", method, specPath)
	}

	var op struct {
		Responses map[string]struct {
			Content map[string]struct {
				Schema map[string]any `json:"schema"`
			} `json:"content"`
		} `json:"responses"`
	}

	if err := json.Unmarshal(raw, &op); err != nil {
		t.Fatal(err)
	}

	content, ok := op.Responses[status].Content["application/json"]
	if !ok {
		t.Fatalf("spec has no JSON %s response for %s %s", status, method, specPath)
	}

	for _, problem := range sc.validate(v, content.Schema, "$") {
		t.Errorf("%s %s: %s", method, specPath, problem)
	}
}

func (sc *schemaChecker) resolve(schema map[string]any) map[string]any {
	for {
		ref, ok := schema["$ref"].(string)
		if !ok {
			return schema
		}

		next, found := sc.components.Schemas[strings.TrimPrefix(ref, "#/components/schemas/")]
		if !found {
			return map[string]any{}
		}

		schema = next
	}
}

//nolint:gocyclo // one branch per JSON type keeps the checker readable.
func (sc *schemaChecker) validate(v any, schema map[string]any, at string) []string {
	schema = sc.resolve(schema)

	if _, composite := schema["oneOf"]; composite {
		return nil // the used schemas have none; skipping keeps the checker honest about what it covers.
	}

	if enum, ok := schema["enum"].([]any); ok {
		if !slices.Contains(enum, v) {
			return []string{fmt.Sprintf("%s: %v is not one of %v", at, v, enum)}
		}
	}

	switch schema["type"] {
	case "string":
		if _, ok := v.(string); !ok {
			return []string{fmt.Sprintf("%s: %T, want string", at, v)}
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return []string{fmt.Sprintf("%s: %T, want boolean", at, v)}
		}
	case "integer":
		if f, ok := v.(float64); !ok || f != math.Trunc(f) {
			return []string{fmt.Sprintf("%s: %v, want integer", at, v)}
		}
	case "number":
		if _, ok := v.(float64); !ok {
			return []string{fmt.Sprintf("%s: %T, want number", at, v)}
		}
	case "array":
		list, ok := v.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s: %T, want array", at, v)}
		}

		items, _ := schema["items"].(map[string]any)

		var problems []string

		for i, item := range list {
			problems = append(problems, sc.validate(item, items, fmt.Sprintf("%s[%d]", at, i))...)
		}

		return problems
	case "object":
		return sc.validateObject(v, schema, at)
	}

	return nil
}

func (sc *schemaChecker) validateObject(v any, schema map[string]any, at string) []string {
	obj, ok := v.(map[string]any)
	if !ok {
		return []string{fmt.Sprintf("%s: %T, want object", at, v)}
	}

	var problems []string

	required, _ := schema["required"].([]any)
	for _, name := range required {
		if key, isStr := name.(string); isStr {
			if _, present := obj[key]; !present {
				problems = append(problems, fmt.Sprintf("%s: required property %q is missing", at, key))
			}
		}
	}

	props, _ := schema["properties"].(map[string]any)

	for name, value := range obj {
		sub, known := props[name].(map[string]any)
		if !known {
			continue // the real API may carry more fields than the spec lists.
		}

		problems = append(problems, sc.validate(value, sub, at+"."+name)...)
	}

	return problems
}

// TestSchemaCheckerCatchesViolations keeps the checker itself honest: a checker
// that accepts everything would make the shape tests pass for any answer.
func TestSchemaCheckerCatchesViolations(t *testing.T) {
	t.Parallel()

	sc := newSchemaChecker(t)

	good := map[string]any{"id": "u", "emailValidated": true, "oauthApps": []any{}, "admin": false, "canPay": false, "preferredMFA": "NONE", "hasPassword": true}

	if got := sc.validate(good, map[string]any{"$ref": "#/components/schemas/UserView"}, "$"); len(got) != 0 {
		t.Fatalf("a valid user view was refused: %v", got)
	}

	for name, mutate := range map[string]func(map[string]any){
		"missing required": func(m map[string]any) { delete(m, "id") },
		"wrong type":       func(m map[string]any) { m["admin"] = "yes" },
		"bad enum":         func(m map[string]any) { m["preferredMFA"] = "SMS" },
	} {
		bad := maps.Clone(good)

		mutate(bad)

		if got := sc.validate(bad, map[string]any{"$ref": "#/components/schemas/UserView"}, "$"); len(got) == 0 {
			t.Errorf("%s: violation not caught", name)
		}
	}
}
