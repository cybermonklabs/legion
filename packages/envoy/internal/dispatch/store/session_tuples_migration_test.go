//go:build testhooks

package store

import (
	"strings"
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

func TestSessionTuplesHistoricalContentStageNeedsNoMarks(t *testing.T) {
	database := openMigratedTestStore(t, lastWithTheEditQueue)
	changeRow(t, database, `drop table session_tuple_marks`)
	migrations, err := RowSecurityContentMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if strings.Contains(migration.Name, "_content_row_security") {
			changeRow(t, database, migration.Up)
		}
	}
	changeRow(t, database, `insert into agent_sessions(id) values('before-mark-migration')`)
}
