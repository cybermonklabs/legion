package store

import (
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
