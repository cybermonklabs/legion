package main

//ci:reads packages/envoy/internal/dispatch/store/migrations/** The view owner test judges shipped view statements in migration order.

import (
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
)

func TestTheOwnerOfEveryShippedGraphEdgesViewChange(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	migrations, err := pgmigrate.Load(os.DirFS("../../../../../.."), testDir)
	if err != nil {
		t.Fatal(err)
	}
	history := newObjectHistory()
	functions := records.FunctionWrites()
	count := 0
	for _, migration := range migrations {
		parsed, err := pgquery.Parse(migration.SQL)
		if err != nil {
			t.Fatalf("%s: %v", migration.Name, err)
		}
		for index, stmt := range parsed.Stmts {
			if view := stmt.Stmt.GetViewStmt(); view == nil || relationOf(view.View) != (relation{schema: "public", name: "graph_edges"}) {
				continue
			}
			count++
			end := len(migration.SQL)
			if stmt.StmtLen != 0 {
				end = int(stmt.StmtLocation + stmt.StmtLen)
			}
			sql := migration.SQL[stmt.StmtLocation:end]
			// A function declared earlier in the file is visible to the view.
			// Relation bindings still come from before the migration.
			withRoutines := history
			for _, earlier := range parsed.Stmts[:index] {
				if name, definition := newRoutine(earlier, migration.SQL); definition != nil {
					if withRoutines == history {
						withRoutines = history.clone()
					}
					withRoutines.putRoutine(name, definition)
				}
			}
			before := objectHistories{withRoutines, withRoutines}
			if _, err := checkAddedMigration(pgmigrate.Migration{SQL: "-- owner: graph\n" + sql}, records, records, functions, before); err != nil {
				t.Errorf("%s under graph: %v", migration.Name, err)
			}
			if _, err := checkAddedMigration(pgmigrate.Migration{SQL: "-- owner: issues\n" + sql}, records, records, functions, before); err == nil ||
				!strings.Contains(err.Error(), `owner "issues" cannot`) || !strings.Contains(err.Error(), `view "graph_edges", owned by "graph"`) {
				t.Errorf("%s under issues: got %v, want a refusal naming graph_edges and both owners", migration.Name, err)
			}
		}
		// Both judges see only the history before this migration, even when it holds multiple statements.
		applyStatements(parsed, migration.SQL, history)
	}
	if count == 0 {
		t.Fatal("no shipped graph_edges view statements")
	}
	t.Logf("judged %d shipped graph_edges view statements under graph and issues", count)
}
