package store

import (
	"testing"
)

func TestSessionTuplesUpgradeAndDownOnAlreadyMigratedDatabase(t *testing.T) {
	database := openStampedTestStore(t)
	down, err := migrationFiles.ReadFile("migrations/20261229080234_session_tuple_marks.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, string(down))
	changeRow(t, database, `delete from schema_migrations where version=20261229080234`)
	changeRow(t, database, `insert into agent_sessions(id,person) values('upgrade-preimage','carol')`)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("apply new migration over an existing predecessor schema: %v", err)
	}
	changeRow(t, database, `insert into session_tuple_marks(session_id) values('upgrade-preimage')`)
	if !sessionTupleMarked(t, database, "upgrade-preimage") {
		t.Fatal("forward migration has no readable mark")
	}
	changeRow(t, database, string(down))
	changeRow(t, database, `insert into agent_sessions(id,person) values('rollback-preimage','carol')`)
	var present bool
	if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.session_tuple_marks') is not null`).Scan(&present); err != nil || present {
		t.Fatalf("down left mark table=%t error=%v", present, err)
	}
}
