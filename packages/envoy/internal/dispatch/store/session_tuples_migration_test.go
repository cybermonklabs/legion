package store

import (
	"slices"
	"testing"
)

func TestSessionTuplesMigrationSupportsContentAndComposedGraph(t *testing.T) {
	for _, graph := range []bool{false, true} {
		name := "content"
		classes := contentSQLRegistry()
		if graph {
			name, classes = "graph", graphPropagationClasses()
		} else {
			for _, tableName := range graphRowSecurityTables {
				table := classes[tableName]
				table.Unkeyed, table.TargetOnly, table.Activated = true, false, false
				classes[tableName] = table
			}
		}
		t.Run(name, func(t *testing.T) {
			database := openTestStore(t)
			before := cloneRowSecurityClasses(classes)
			for tableName, table := range before {
				table.sessionTuplesBefore = true
				before[tableName] = table
			}
			if graph {
				installPropagation(t, database, before, graphRowSecurityTables...)
			} else {
				installPropagation(t, database, before)
			}
			changeRow(t, database, `drop table session_tuple_marks`)
			sessionTupleSeed(t, database, "migration", 201, 0, 0)
			up, err := RowSecuritySessionTuplesSQL(classes)
			if err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, up)
			var privilege bool
			if err := database.Pool.QueryRow(t.Context(), `select has_table_privilege('dispatch_app','session_tuple_marks','SELECT')`).Scan(&privilege); err != nil || privilege {
				t.Fatalf("request grant=%t error=%v", privilege, err)
			}
			changeRow(t, database, `insert into agent_sessions(id,person) values('migration','carol')`)
			if marked := sessionTupleMarked(t, database, "migration"); marked != graph {
				t.Fatalf("installed graph=%t, first use marked=%t", graph, marked)
			}
		})
	}
}

func TestSessionTuplesMigrationNamesEveryChangedStamper(t *testing.T) {
	classes := graphPropagationClasses()
	got := sessionTupleStampers(classes)
	want := []string{"ask_block_refs", "block_refs", "comment_block_refs", "events", "graph_tuples", "message_block_refs", "refs", "workflow_tuples", "write_suggestions"}
	if !slices.Equal(got, want) {
		t.Fatalf("session target stampers=%v want=%v", got, want)
	}
}

func TestSessionTuplesHistoricalContentStageNeedsNoMarks(t *testing.T) {
	database := openTestStore(t)
	changeRow(t, database, `drop table session_tuple_marks`)
	migrations, err := RowSecurityContentMigrations(droppedContentClasses)
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if migration.Name == "20261225193612_content_row_security" {
			changeRow(t, database, migration.Up)
		}
	}
	changeRow(t, database, `insert into agent_sessions(id) values('before-mark-migration')`)
}
