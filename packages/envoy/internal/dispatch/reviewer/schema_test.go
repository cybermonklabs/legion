package reviewer

import "testing"

func TestRewriteSchemasKeepTheirWireForm(t *testing.T) {
	for _, row := range []struct {
		kind Kind
		want string
	}{
		{KindIssue, `{"additionalProperties":false,"properties":{"title":{"type":"string"},"body":{"type":"string"}},"required":["title","body"],"type":"object"}`},
		{KindComment, `{"additionalProperties":false,"properties":{"body":{"type":"string"}},"required":["body"],"type":"object"}`},
		{KindAsk, `{"additionalProperties":false,"properties":{"body":{"type":"string"},"options":{"items":{"additionalProperties":false,"properties":{"label":{"type":"string"},"description":{"type":"string"}},"required":["label","description"],"type":"object"},"type":"array"},"multiple":{"type":"boolean"}},"required":["body","options","multiple"],"type":"object"}`},
	} {
		t.Run(string(row.kind), func(t *testing.T) {
			if got := string(rewriteSchema(row.kind, false)); got != row.want {
				t.Errorf("rewrite schema = %s, want %s", got, row.want)
			}
		})
	}
	const definitions = `{"additionalProperties":false,"properties":{"definitions":{"items":{"additionalProperties":false,"properties":{"words":{"type":"string"},"meaning":{"type":"string"},"links":{"items":{"type":"string"},"type":"array"}},"required":["words","meaning","links"],"type":"object"},"type":"array"}},"required":["definitions"],"type":"object"}`
	if string(defineSchema) != definitions {
		t.Errorf("definition schema = %s, want %s", defineSchema, definitions)
	}
}

func TestStructuredSchemaKeepsItsClosedObjectMembers(t *testing.T) {
	schema := object(property{"answer", stringSchema})
	if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatalf("object schema is not closed: %+v", schema)
	}
	const want = `{"additionalProperties":false,"properties":{"answer":{"type":"string"}},"required":["answer"],"type":"object"}`
	if got := string(mustJSON(schema)); got != want {
		t.Fatalf("closed object schema = %s, want %s", got, want)
	}
}
