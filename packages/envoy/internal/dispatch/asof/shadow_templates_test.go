package asof

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ShadowsWith writes from the templates the text it wrote when shadowList called each definition
// at the cut's literal: each shadow's member alone, and the list of every shadow in the order of
// shadows, with every history fill done (each history reader) and with none (each payload
// derivation). The cuts are the first instant of the year 1, a whole second and a cut with every
// fractional digit. The test lives in package asof because Definition and Payload are the
// package's own.
func TestEachShadowsTemplateWritesItsDefinition(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"0001-01-01T00:00:00Z", "2026-12-01T00:00:00Z", "2026-12-01T12:34:56.789012Z"} {
		cut, err := ParseCut(raw)
		if err != nil {
			t.Fatalf("ParseCut(%q): %v", raw, err)
		}
		for _, histories := range []store.HistoryDone{store.AllHistoriesDone, 0} {
			members := make([]string, len(shadows))
			for index := range shadows {
				table := shadows[index].Table
				members[index] = memberAt(shadows[index], histories, cut)
				if got := ShadowsWith(cut, histories, table); got != members[index] {
					t.Errorf("ShadowsWith(%s, %b, %s) differs from its definition's member %s", raw, histories, table, difference(got, members[index]))
				}
			}
			if got, want := ShadowsWith(cut, histories, ShadowedTables()...), strings.Join(members, ",\n"); got != want {
				t.Errorf("ShadowsWith(%s, %b, every shadowed table) differs from every definition's member %s", raw, histories, difference(got, want))
			}
		}
	}
}

// BindWith writes the shadow of each entity whose history fill its set holds from the entity's
// history reader (Definition) and the shadow of each other entity from its payload derivation
// (Payload), and every shadow of no typed history from its Definition; Bind writes every history
// reader. Each set holds every other entity of store.HistoryEntities, so each entity is bound once
// with its fill in the set and once with it out: a statement of each shadowed table alone, and one
// of every shadowed table, whose list keeps the order of shadows.
func TestBindWithWritesTheHistoryOfEachFillDoneAndThePayloadOfEachOwed(t *testing.T) {
	t.Parallel()
	cut, err := ParseCut("2026-12-01T12:34:56.789012Z")
	if err != nil {
		t.Fatal(err)
	}
	var even store.HistoryDone
	for index := 0; index < len(store.HistoryEntities); index += 2 {
		even |= 1 << index
	}
	for _, histories := range []store.HistoryDone{even, store.AllHistoriesDone &^ even} {
		t.Run(fmt.Sprintf("the set %012b", histories), func(t *testing.T) {
			members := make([]string, len(shadows))
			for index := range shadows {
				s := shadows[index]
				members[index] = memberAt(s, histories, cut)
				sql := "select * from " + s.Table
				if got, err := BindWith(sql, cut, histories); err != nil || got != "with "+members[index]+"\n"+sql {
					t.Errorf("BindWith(%q) of the set %b = %v, differs from its %s member %s", sql, histories, err, definitionOf(s, histories), difference(got, "with "+members[index]+"\n"+sql))
				}
				if got, err := Bind(sql, cut); err != nil || got != "with "+memberAt(s, store.AllHistoriesDone, cut)+"\n"+sql {
					t.Errorf("Bind(%q) = %v, differs from its Definition's member %s", sql, err, difference(got, "with "+memberAt(s, store.AllHistoriesDone, cut)+"\n"+sql))
				}
			}
			sql := "select 1 from " + strings.Join(ShadowedTables(), ", ")
			want := "with " + strings.Join(members, ",\n") + "\n" + sql
			if got, err := BindWith(sql, cut, histories); err != nil || got != want {
				t.Errorf("BindWith of a statement of every shadowed table and the set %b = %v, differs from each chosen member %s", histories, err, difference(got, want))
			}
		})
	}
}

// memberAt is the WITH member of s at cut under histories, written from the definition that
// definitionOf names.
func memberAt(s shadow, histories store.HistoryDone, cut Cut) string {
	definition := s.Definition
	if definitionOf(s, histories) == "payload derivation" {
		definition = s.Payload
	}
	return s.Table + " as not materialized (" + definition(cut.Literal()) + ")"
}

// definitionOf names the definition of s that a read under histories binds: the payload
// derivation of an entity whose fill histories does not hold, else Definition.
func definitionOf(s shadow, histories store.HistoryDone) string {
	if s.Payload != nil && !histories.Of(s.Table) {
		return "payload derivation"
	}
	return "Definition"
}

// A definition that writes its cut in another form than the literal it is given has a template
// that differs from it at a real cut, and templateOf, which makes each shadow's template when the
// package starts, panics naming the definition's table: a definition that doubles the quotes of
// its cut, one that writes all but the cut's first byte, and one that writes a constant time in
// place of the sentinel and the cut at any other cut.
func TestATemplateThatIsNotItsDefinitionPanicsNamingItsTable(t *testing.T) {
	t.Parallel()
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
			template := templateOf(row.Table, row.Definition)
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
