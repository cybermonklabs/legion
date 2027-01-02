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
	const kept = `{"additionalProperties":false,"properties":{"body":{"type":"string"},"kept":{"items":{"enum":["most_words","no_record_tags","no_record_run","fence_lines","comment_first_line","record_facts"],"type":"string"},"type":"array"}},"required":["body","kept"],"type":"object"}`
	if got := string(rewriteSchema(KindComment, true)); got != kept {
		t.Errorf("rewrite schema with instructions = %s, want %s", got, kept)
	}
	const definitions = `{"additionalProperties":false,"properties":{"definitions":{"items":{"additionalProperties":false,"properties":{"words":{"type":"string"},"meaning":{"type":"string"},"links":{"items":{"type":"string"},"type":"array"}},"required":["words","meaning","links"],"type":"object"},"type":"array"}},"required":["definitions"],"type":"object"}`
	if string(defineSchema) != definitions {
		t.Errorf("definition schema = %s, want %s", defineSchema, definitions)
	}
}
