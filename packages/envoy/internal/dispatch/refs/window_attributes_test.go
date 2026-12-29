package refs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEmbeddedBlockAttributesAgreeWithTheReaderPolicyAndSQL(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	for _, typ := range schema.Types {
		for _, attribute := range typ.Attributes {
			input := ":::" + typ.Name + "{#b " + attribute.Name + "=\"fieldvalue\"}\nBody.\n:::"
			want := input
			if pmdoc.BlockAttributeReadRule(typ.Name, attribute.Name) != pmdoc.AttributeServed {
				want = ":::" + typ.Name + "{#b }\nBody.\n:::"
			}
			var sql string
			if err := db.Pool.QueryRow(t.Context(), `select public.document_without_unserved_attributes($1)`, input).Scan(&sql); err != nil {
				t.Fatal(err)
			}
			if goText := pmdoc.WithoutUnservedAttributes(input); goText != want || sql != want {
				t.Errorf("%s.%s: Go %q, SQL %q, want %q", typ.Name, attribute.Name, goText, sql, want)
			}
		}
	}
	for _, row := range []struct{ name, input, want string }{
		{"quoted", `:::plan_task{#b needs="dispatch://PRIV-1/spec#b-a" issue="dispatch://PRIV-2" owner="writer"}`, `:::plan_task{#b   owner="writer"}`},
		{"inside another value", `:::plan_task{#b owner="literal issue= and needs=" issue="dispatch://PRIV-1"}`, `:::plan_task{#b owner="literal issue= and needs=" }`},
		{"entities", `:::plan_task{#b owner="literal &#x22; needs=&#x22;kept&#x22;" needs="gone"}`, `:::plan_task{#b owner="literal &#x22; needs=&#x22;kept&#x22;" }`},
		{"list and quote", "> 1. :::plan_task{#b needs=\"gone\"}\n> Body.\n> :::", "> 1. :::plan_task{#b }\n> Body.\n> :::"},
		{"four colons", `::::plan_task{#b issue="gone"}`, `::::plan_task{#b }`},
		{"carriage returns", ":::plan_task{#b needs=\"gone\"}\r\nBody.\r\n:::\r\n", ":::plan_task{#b }\r\nBody.\r\n:::\r\n"},
		{"code fence", "```md\n:::plan_task{#b needs=\"gone\"}\nBody.\n:::\n```", "```md\n:::plan_task{#b }\nBody.\n:::\n```"},
		{"other block", `:::check{#b serves="dispatch://PRIV-1/spec#b-r1"}`, `:::check{#b serves="dispatch://PRIV-1/spec#b-r1"}`},
		{"ask prose", ":::ask{#b state=\"answered\" answer=\"gone\"}\nWhich?\n\n- East: near\n:::", ":::ask{#b  }\nWhich?\n\n- East: near\n:::"},
		{"wrong opener", `plan_task needs="kept"`, `plan_task needs="kept"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			var sql string
			if err := db.Pool.QueryRow(t.Context(), `select public.document_without_unserved_attributes($1)`, row.input).Scan(&sql); err != nil {
				t.Fatal(err)
			}
			if got := pmdoc.WithoutUnservedAttributes(row.input); got != row.want || sql != row.want {
				t.Errorf("Go %q, SQL %q, want %q", got, sql, row.want)
			}
			if strings.Contains(row.input, ":::plan_task{") {
				var keyword string
				if err := db.Pool.QueryRow(t.Context(), `select search_without_plan_bindings($1)`, row.input).Scan(&keyword); err != nil || keyword != row.want {
					t.Errorf("keyword normalizer %q (%v), want %q", keyword, err, row.want)
				}
			}
		})
	}
}
