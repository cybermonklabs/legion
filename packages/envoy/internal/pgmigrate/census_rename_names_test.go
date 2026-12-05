package pgmigrate

import (
	"context"
	"testing"
)

// After a pending table rename, a later pending statement that names the renamed table by its
// new name, in any spelling Postgres resolves to that table, is refused where the census refuses
// it on a table over the limit: the census either reads it against the renamed table or does not
// admit the rename. A new name that needs quotes, such as one with capital letters, is spelled
// with quotes by every statement that reaches it.
func TestCensusRefusesAStatementOnARenamedTableUnderEverySpellingOfItsNewName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, row := range []struct {
		name, rename, statement string
	}{
		{"bare", "alter table text_trees rename to text_trees_retired;", `delete from text_trees_retired`},
		{"quoted lower case", "alter table text_trees rename to text_trees_retired;", `delete from "text_trees_retired"`},
		{"with its schema", "alter table text_trees rename to text_trees_retired;", `delete from public.text_trees_retired`},
		{"quoted with its schema", "alter table text_trees rename to text_trees_retired;", `delete from public."text_trees_retired"`},
		{"quoted schema and name", "alter table text_trees rename to text_trees_retired;", `delete from "public"."text_trees_retired"`},
		{"quoted capitals", `alter table text_trees rename to "Text_Trees_Retired";`, `delete from "Text_Trees_Retired"`},
		{"quoted capitals with its schema", `alter table text_trees rename to "Text_Trees_Retired";`, `delete from public."Text_Trees_Retired"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := renameCensusDatabase(t, ctx, textTreesFixture)
			if _, err := conn.Exec(ctx, "begin; "+row.rename+" "+row.statement+"; rollback;"); err != nil {
				t.Fatalf("Postgres refuses the rename and the statement, so the row proves nothing: %v", err)
			}
			pending := censusWithOptions(t, ctx, conn, []string{row.rename, row.statement}, CensusOptions{TableLimit: 1})
			if len(pending[0].Refusals) != 0 {
				return
			}
			entry := pending[1]
			if len(entry.Refusals) == 0 {
				t.Fatalf("the census admitted %q (as %q) and then %q, which deletes every row of the renamed text_trees; want a size refusal (tables %+v)",
					row.rename, pending[0].TableSizeExemption, row.statement, entry.Tables)
			}
			if !sizesATableAboveTheLimit(entry) {
				t.Errorf("%q: tables %+v, want the renamed text_trees sized above the limit", row.statement, entry.Tables)
			}
		})
	}
}
