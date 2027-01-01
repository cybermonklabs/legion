package store

import (
	"strings"
	"testing"
)

func TestSessionTuplesUpgradeAndDownOnAlreadyMigratedDatabase(t *testing.T) {
	database := openTestStore(t)
	down := func() {
		t.Helper()
		for _, name := range []string{"20270102000007_joined_row_security", "20270102000006_joined_row_security_functions", "20261229080234_session_tuple_marks"} {
			file, err := migrationFiles.ReadFile("migrations/" + name + ".down.sql")
			if err != nil {
				t.Fatal(err)
			}
			version, _, _ := strings.Cut(name, "_")
			changeRow(t, database, string(file)+"; delete from schema_migrations where version = "+version)
		}
	}
	down()
	changeRow(t, database, `insert into agent_sessions(id,person) values('upgrade-preimage','carol')`)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("apply new migration over an existing predecessor schema: %v", err)
	}
	changeRow(t, database, `insert into session_tuple_marks(session_id) values('upgrade-preimage')`)
	if !sessionTupleMarked(t, database, "upgrade-preimage") {
		t.Fatal("forward migration has no readable mark")
	}
	down()
	changeRow(t, database, `insert into agent_sessions(id,person) values('rollback-preimage','carol')`)
	var present bool
	if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.session_tuple_marks') is not null`).Scan(&present); err != nil || present {
		t.Fatalf("down left mark table=%t error=%v", present, err)
	}
}
