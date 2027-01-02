package store

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/statements"
)

const (
	tableStatementsPath = "packages/envoy/internal/dispatch/store/table_statements.txt"
	standingTablesPath  = "packages/envoy/internal/dispatch/store/testdata/standing_tables.txt"
	standingTablesSum   = "2a4b60e71f832f2d8dea48c30f7f30b8f7fbfbd1ceb7af9fc1550da1f64b4846"
)

var tableWords = statements.Words{
	Thing: "table",
	Says:  "what it holds",
	Same:  "hold the same thing",
	Missing: "has no line in " + tableStatementsPath + ". Look there first for a table that holds the same thing. If none does, " +
		"add a line that says what this one holds and which table is the nearest; the head of the file gives the form. " +
		"Name the table in a list of packages/dispatch/e2e/reset.ts too, unless the reset reaches it through a foreign key: " +
		"the browser test that finds it missing there is none of a pull request's fast checks",
	Until:    `"until <end>, then <issue> deletes it"`,
	Replaces: `"replaces <table>"`,
	Nearest:  `"nearest <table>: <why>"`,
}

func TestEveryTableStatesWhatItHolds(t *testing.T) {
	t.Parallel()
	stated, err := os.ReadFile("table_statements.txt")
	if err != nil {
		t.Fatal(err)
	}
	standing, err := os.ReadFile("testdata/standing_tables.txt")
	if err != nil {
		t.Fatal(err)
	}
	if problem := standingTablesRefusal(standing); problem != "" {
		t.Error(problem)
	}
	if standingTablesRefusal(append(slices.Clone(standing), "aaa_second_posts\n"...)) == "" {
		t.Errorf("control, a table added to %s: no refusal", standingTablesPath)
	}
	database := openTestStore(t)
	tables, sources := tablesAndSources(readCatalogRelations(t, database))
	for _, problem := range tableRefusals(string(stated), string(standing), tables, sources) {
		t.Error(problem)
	}
	if t.Failed() {
		return
	}

	if _, err := database.Pool.Exec(t.Context(), `create table aaa_second_posts (id bigint)`); err != nil {
		t.Fatal(err)
	}
	tables, sources = tablesAndSources(readCatalogRelations(t, database))
	problems := tableRefusals(string(stated), string(standing), tables, sources)
	if len(problems) != 1 || !strings.Contains(problems[0], "aaa_second_posts has no line") {
		t.Errorf("control, a table with no statement: %q, want it named alone", problems)
	}
}

func TestOnlyATableWithRowsOfItsOwnHasAStatement(t *testing.T) {
	t.Parallel()
	tables, sources := tablesAndSources(map[string]catalogRelation{
		"list":  {Name: "list", View: true},
		"part":  {Name: "part", PartitionOf: "posts"},
		"posts": {Name: "posts"},
	})
	const posts = "posts text | the posts"
	for _, row := range []struct{ name, stated, want string }{
		{"a view and a partition have none", posts, ""},
		{"a view has one", "list view | the list | from posts\n" + posts, "list has a statement, and it is no table"},
		{"a partition has one", "part text | a part\n" + posts, "part has a statement, and it is no table"},
		{"a table is made from a view", "posts view | the posts | from list", ""},
	} {
		got := tableRefusals(row.stated, "posts\n", tables, sources)
		if len(got) != min(1, len(row.want)) || !strings.Contains(strings.Join(got, ""), row.want) {
			t.Errorf("%s: %q, want %q", row.name, got, row.want)
		}
	}
}

func standingTablesRefusal(standing []byte) string {
	return statements.StandingRefusal(standingTablesPath, standingTablesSum, standing, tableWords)
}

func tableRefusals(stated, standing string, tables, sources []string) []string {
	read, problems := statements.Read(tableStatementsPath, stated)
	set := statements.Set{
		Words: tableWords, Stated: read, Standing: statements.Lines(standing), Concepts: statements.Concepts, Exist: tables, Sources: sources,
	}
	return append(problems, set.Refusals()...)
}

func tablesAndSources(catalog map[string]catalogRelation) (tables, sources []string) {
	for name, relation := range catalog {
		if relation.holdsRows() {
			tables = append(tables, name)
		} else {
			sources = append(sources, name)
		}
	}
	return tables, sources
}
