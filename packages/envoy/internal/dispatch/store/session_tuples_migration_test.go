package store

import (
	"slices"
	"strings"
	"testing"
)

func TestSessionTuplesHistoricalContentStageNeedsNoMarks(t *testing.T) {
	database := openTestStore(t)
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

func TestSessionTuplesMigrationNamesEveryChangedStamper(t *testing.T) {
	classes := graphPropagationClasses()
	got := sessionTupleStampers(classes)
	want := []string{"ask_block_refs", "block_refs", "comment_block_refs", "events", "graph_tuples", "message_block_refs", "refs", "workflow_tuples", "write_suggestions"}
	if !slices.Equal(got, want) {
		t.Fatalf("session target stampers=%v want=%v", got, want)
	}
}
