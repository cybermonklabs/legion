package asof

import (
	"fmt"
	"strings"
	"testing"
)

// Shadows writes from the templates the text it wrote when shadowList called each Definition at
// the cut's literal: each shadow's member alone, and the list of every shadow in the order of
// shadows. The cuts are the first instant of the year 1, a whole second and a cut with every
// fractional digit. The test lives in package asof because Definition is the package's own.
func TestEachShadowsTemplateWritesItsDefinition(t *testing.T) {
	for _, raw := range []string{"0001-01-01T00:00:00Z", "2026-12-01T00:00:00Z", "2026-12-01T12:34:56.789012Z"} {
		cut, err := ParseCut(raw)
		if err != nil {
			t.Fatalf("ParseCut(%q): %v", raw, err)
		}
		literal := cut.Literal()
		members := make([]string, len(shadows))
		for index := range shadows {
			table := shadows[index].Table
			members[index] = table + " as not materialized (" + shadows[index].Definition(literal) + ")"
			if got := Shadows(cut, table); got != members[index] {
				t.Errorf("Shadows(%s, %s) differs from its Definition's member %s", raw, table, difference(got, members[index]))
			}
		}
		if got, want := Shadows(cut, ShadowedTables()...), strings.Join(members, ",\n"); got != want {
			t.Errorf("Shadows(%s, every shadowed table) differs from every Definition's member %s", raw, difference(got, want))
		}
	}
}

// A definition that writes its cut in another form than the literal it is given has a template
// that differs from it at a real cut, and templateOf, which makes each shadow's template when the
// package starts, panics naming the definition's table: a definition that doubles the quotes of
// its cut, one that writes all but the cut's first byte, and one that writes a constant time in
// place of the sentinel and the cut at any other cut.
func TestATemplateThatIsNotItsDefinitionPanicsNamingItsTable(t *testing.T) {
	for _, row := range []shadow{
		{Table: "doubled_quotes", Definition: func(cut string) string {
			return "select * from public.doubled_quotes where created_at <= " + strings.ReplaceAll(cut, "'", "''")
		}},
		{Table: "cut_tail", Definition: func(cut string) string {
			return "select * from public.cut_tail where created_at <= " + cut[1:]
		}},
		{Table: "constant_cut", Definition: func(cut string) string {
			if cut == cutSentinel {
				cut = "'2026-12-01T00:00:00.000000Z'::timestamptz"
			}
			return "select * from public.constant_cut where created_at <= " + cut
		}},
	} {
		t.Run(row.Table, func(t *testing.T) {
			defer func() {
				recovered := recover()
				if recovered == nil {
					return
				}
				if message, _ := recovered.(string); !strings.Contains(message, "the shadow of "+row.Table+" ") {
					t.Errorf("templateOf(%s) panicked with %v, want a panic that names %s", row.Table, recovered, row.Table)
				}
			}()
			template := templateOf(row)
			t.Errorf("templateOf(%s) = %q, want a panic", row.Table, template.parts)
		})
	}
}

// difference says where got first differs from want, with the next bytes of each from there.
func difference(got, want string) string {
	at := 0
	for at < len(got) && at < len(want) && got[at] == want[at] {
		at++
	}
	return fmt.Sprintf("at byte %d (got %d bytes, want %d): got %q, want %q",
		at, len(got), len(want), got[at:min(at+80, len(got))], want[at:min(at+80, len(want))])
}
