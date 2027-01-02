package routing

import (
	"strings"
	"testing"
)

func TestTheClientShapeComparisonSeesWhatAClientReads(t *testing.T) {
	t.Parallel()
	differing := []struct {
		member string
		a, b   string
		names  string
	}{
		{"type", `{"type":"string"}`, `{"type":"integer"}`, "/type"},
		{"a type list", `{"type":["string","null"]}`, `{"type":["string"]}`, "/type"},
		{"format", `{"type":"integer","format":"int64"}`, `{"type":"integer"}`, "/format"},
		{"enum", `{"enum":["a","b"]}`, `{"enum":["a","c"]}`, "/enum"},
		{"required", `{"required":["a","b"]}`, `{"required":["a"]}`, "/required"},
		{"a property", `{"properties":{"a":{"type":"string"}}}`, `{"properties":{}}`, "/properties/a"},
		{"a property's own schema", `{"properties":{"a":{"type":"string"}}}`, `{"properties":{"a":{"type":"boolean"}}}`, "/properties/a/type"},
		{"items", `{"type":"array","items":{"type":"string"}}`, `{"type":"array","items":{"type":"number"}}`, "/items/type"},
		{"additionalProperties", `{"type":"object","additionalProperties":false}`, `{"type":"object"}`, "/additionalProperties"},
		{"additionalProperties as a schema", `{"additionalProperties":{"type":"string"}}`, `{"additionalProperties":{"type":"integer"}}`, "/additionalProperties/type"},
		{"anyOf", `{"anyOf":[{"$ref":"#/components/schemas/A"},{"type":"null"}]}`, `{"anyOf":[{"$ref":"#/components/schemas/A"}]}`, "/anyOf"},
		{"oneOf", `{"oneOf":[{"type":"string"},{"type":"integer"}]}`, `{"oneOf":[{"type":"string"},{"type":"boolean"}]}`, "/oneOf"},
		{"allOf", `{"allOf":[{"$ref":"#/components/schemas/A"}]}`, `{"allOf":[{"$ref":"#/components/schemas/B"}]}`, "/allOf"},
		{"a $ref target", `{"$ref":"#/components/schemas/A"}`, `{"$ref":"#/components/schemas/B"}`, "/$ref"},
		{"a bound", `{"type":"integer","minimum":1}`, `{"type":"integer","minimum":0}`, "/minimum"},
		{"a length bound", `{"type":"string","maxLength":10}`, `{"type":"string"}`, "/maxLength"},
		{"description", `{"type":"string","description":"The key."}`, `{"type":"string","description":"A key."}`, "/description"},
		{"default", `{"type":"integer","default":50}`, `{"type":"integer"}`, "/default"},
		{"dependentRequired", `{"type":"object","dependentRequired":{"a":["b"]}}`, `{"type":"object"}`, "/dependentRequired"},
		{"uniqueItems", `{"type":"array","uniqueItems":true}`, `{"type":"array"}`, "/uniqueItems"},
		{"readOnly", `{"type":"string","readOnly":true}`, `{"type":"string"}`, "/readOnly"},
		{"writeOnly", `{"type":"string","writeOnly":true}`, `{"type":"string"}`, "/writeOnly"},
		{"x-discriminator", `{"x-discriminator":{"propertyName":"kind"}}`, `{"x-discriminator":{"propertyName":"type"}}`, "/x-discriminator"},
	}
	for _, c := range differing {
		t.Run(c.member, func(t *testing.T) {
			diff := ClientShapeDiff([]byte(c.a), []byte(c.b))
			if len(diff) != 1 || !strings.HasPrefix(diff[0], c.names+":") {
				t.Fatalf("ClientShapeDiff(%s, %s) = %q, want one difference at %s", c.a, c.b, diff, c.names)
			}
		})
	}

	same := []struct {
		name string
		a, b string
	}{
		{"a type list's order", `{"type":["string","null"]}`, `{"type":["null","string"]}`},
		{"required's order", `{"required":["a","b"]}`, `{"required":["b","a"]}`},
		{"an enum's order", `{"enum":["a","b"]}`, `{"enum":["b","a"]}`},
		{"key order", `{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"integer"}}}`, `{"properties":{"b":{"type":"integer"},"a":{"type":"string"}},"type":"object"}`},
		{"an arm's order", `{"anyOf":[{"$ref":"#/components/schemas/A"},{"type":"null"}]}`, `{"anyOf":[{"type":"null"},{"$ref":"#/components/schemas/A"}]}`},
		{"a member no client reads", `{"type":"string","title":"Key","examples":["a"]}`, `{"type":"string"}`},
	}
	for _, c := range same {
		t.Run("no difference in "+c.name, func(t *testing.T) {
			diff := ClientShapeDiff([]byte(c.a), []byte(c.b))
			if len(diff) != 0 {
				t.Fatalf("ClientShapeDiff(%s, %s) = %q, want none", c.a, c.b, diff)
			}
		})
	}

	if diff := ClientShapeDiff([]byte(`{`), []byte(`{}`)); len(diff) != 1 || !strings.HasPrefix(diff[0], ":") {
		t.Fatalf("ClientShapeDiff of a schema that is no JSON = %q, want one difference at the root", diff)
	}
}
