package store

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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
		"add a line that says what this one holds and which table is the nearest; the head of the file gives the form",
	Until:    `"until <end>, then <issue> deletes it"`,
	Replaces: `"replaces <table>"`,
	Nearest:  `"nearest <table>: <why>"`,
}

type statedRelation struct {
	Name            string
	View, Partition bool
}

func (relation statedRelation) holdsRows() bool {
	return relation.Name != "" && !relation.View && !relation.Partition
}

func readStatedRelations(t *testing.T, database *Store) map[string]statedRelation {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select case when n.nspname = 'public' then '' else n.nspname || '.' end || c.relname, c.relkind in ('v', 'm'), c.relispartition
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname <> 'information_schema' and n.nspname !~ '^pg_' and c.relkind in ('r', 'p', 'v', 'm', 'f')
			and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')`)
	if err != nil {
		t.Fatalf("read the tables and views of the schema: %v", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[statedRelation])
	if err != nil {
		t.Fatalf("read the tables and views of the schema: %v", err)
	}
	relations := make(map[string]statedRelation, len(read))
	for _, relation := range read {
		relations[relation.Name] = relation
	}
	return relations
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
	for _, problem := range tableRefusals(string(stated), string(standing), readStatedRelations(t, database)) {
		t.Error(problem)
	}
	if t.Failed() {
		return
	}

	if _, err := database.Pool.Exec(t.Context(), `create table aaa_second_posts (id bigint)`); err != nil {
		t.Fatal(err)
	}
	problems := tableRefusals(string(stated), string(standing), readStatedRelations(t, database))
	if len(problems) != 1 || !strings.Contains(problems[0], "aaa_second_posts has no line") {
		t.Errorf("control, a table with no statement: %q, want it named alone", problems)
	}
}

func TestOnlyATableWithRowsOfItsOwnHasAStatement(t *testing.T) {
	t.Parallel()
	relations := map[string]statedRelation{
		"list":  {Name: "list", View: true},
		"part":  {Name: "part", Partition: true},
		"posts": {Name: "posts"},
	}
	const posts = "posts text | the posts"
	for _, row := range []struct{ name, stated, want string }{
		{"a view and a partition have none", posts, ""},
		{"a view has one", "list view | the list | from posts\n" + posts, "list has a statement, and it is no table"},
		{"a partition has one", "part text | a part\n" + posts, "part has a statement, and it is no table"},
		{"a table is made from a view", "posts view | the posts | from list", ""},
	} {
		got := tableRefusals(row.stated, "posts\n", relations)
		if len(got) != min(1, len(row.want)) || !strings.Contains(strings.Join(got, ""), row.want) {
			t.Errorf("%s: %q, want %q", row.name, got, row.want)
		}
	}
}

func standingTablesRefusal(standing []byte) string {
	return statements.StandingRefusal(standingTablesPath, standingTablesSum, standing, tableWords)
}

func tableRefusals(stated, standing string, relations map[string]statedRelation) []string {
	read, problems := statements.Read(tableStatementsPath, stated)
	set := statements.Set{Words: tableWords, Stated: read, Standing: statements.Lines(standing), Concepts: statements.Concepts}
	for name, relation := range relations {
		if relation.holdsRows() {
			set.Exist = append(set.Exist, name)
		} else {
			set.Sources = append(set.Sources, name)
		}
	}
	return append(problems, set.Refusals()...)
}
