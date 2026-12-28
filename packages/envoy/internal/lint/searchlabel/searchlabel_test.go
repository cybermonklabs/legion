package searchlabel

import (
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

const (
	apiPackage  = "github.com/sjawhar/envoy/internal/dispatch/api"
	docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"
)

var testAllowed = map[string]string{
	"internal/dispatch/docs/decision_restore.go: issueRestore.moveRows": "an ask moves to a block of its own issue's spec",
	"internal/dispatch/api/issues.go: relabelledKey":                    "a move outside any function, named by its value",
}

// If this test fails because it is brittle, delete it.
func TestAMoveOfAnItemOrItsOwnerIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testAllowed), apiPackage, docsPackage)
}

func TestEachFormOfAnUpdateIsReadForEachColumn(t *testing.T) {
	t.Parallel()
	forms := []string{
		"update TABLE set COLUMN = $2 where id = $1",
		"update public.TABLE as x set title = (select title from issues where key = $3), \"COLUMN\" = $2 where id = $1",
		"update TABLE set (title, COLUMN) = ($2, $3) where id = $1",
		"insert into TABLE (id) values ($1) on conflict (id) do update set title = 'a, from b', COLUMN = excluded.COLUMN",
		"merge into TABLE x using issues i on x.id = $1 when matched then update set COLUMN = i.key when not matched then do nothing",
		"with moved as (update TABLE set COLUMN = $2 where id = $1 returning id) insert into users (id) select id from moved on conflict (id) do update set title = $3",
	}
	for _, guarded := range []map[string][]string{Columns, Address} {
		for table, columns := range guarded {
			for _, column := range columns {
				for _, form := range forms {
					statement := func(set string) string {
						return strings.NewReplacer("TABLE", table, "COLUMN", set).Replace(form)
					}
					if !sets(statement(column), guarded) {
						t.Errorf("%q sets %s of %s and is not reported", statement(column), column, table)
					}
					if sets(statement("body"), guarded) {
						t.Errorf("%q sets no guarded column of %s and is reported", statement("body"), table)
					}
				}
			}
		}
	}
	for _, kept := range []string{
		"insert into users (id) values ($1) on conflict (id) do update set project_key = $2",
		"update issues set title = $2 where project_key = $3 and key = $1",
		"insert into artifacts (id, slug) values ($1, $2) on conflict (id) do nothing",
	} {
		if sets(kept, Columns) || sets(kept, Address) {
			t.Errorf("%q moves nothing and is reported", kept)
		}
	}
}
