package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const taskFormSinceVersion = 20261228105606

// TestTheTaskFormSinceMigrationMovesTheFieldsAndItsDownRestoresThem holds migration
// 20261228105606: it moves plan_task's role, agent and model from since 24 (what 20261225031719
// stored) to since 25, keeping creatable_since 25, its down file restores 24, and running it again
// moves them again. Schema 24 (#13831's build) does not know these fields, so the stored since
// must be 25.
func TestTheTaskFormSinceMigrationMovesTheFieldsAndItsDownRestoresThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var migration pgmigrate.Migration
	for _, shipped := range shippedMigrations(t) {
		if shipped.Version == taskFormSinceVersion {
			migration = shipped
			break
		}
	}
	if migration.Down == "" {
		t.Fatalf("migration %d needs its down file", taskFormSinceVersion)
	}
	database := openMigratedTestStore(t, migrationBefore(t, taskFormSinceVersion))
	read := func(when string, since int) {
		t.Helper()
		for _, id := range []string{"plan_task/role", "plan_task/agent", "plan_task/model"} {
			var gotSince, gotCreatable int
			if err := database.Pool.QueryRow(ctx, `select (attributes->>'since')::int, (attributes->>'creatable_since')::int
				from graph_nodes where kind = 'attribute' and id = $1`, id).Scan(&gotSince, &gotCreatable); err != nil {
				t.Fatalf("%s: read %s: %v", when, id, err)
			}
			if gotSince != since || gotCreatable != 25 {
				t.Errorf("%s: %s has since %d, creatable_since %d; want %d, 25", when, id, gotSince, gotCreatable, since)
			}
		}
	}
	up := func() {
		t.Helper()
		if err := database.migrate(ctx, migrationsThrough(t, taskFormSinceVersion)); err != nil {
			t.Fatalf("apply migration %d: %v", taskFormSinceVersion, err)
		}
	}
	down := func() {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, statement := range pgmigrate.Statements(migration.Down) {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("run the down file of %d: %v", taskFormSinceVersion, err)
			}
		}
		if _, err := tx.Exec(ctx, `delete from schema_migrations where version = $1`, taskFormSinceVersion); err != nil {
			t.Fatalf("remove the recorded version: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the down file: %v", err)
		}
	}
	read("before the migration", 24)
	up()
	read("after the migration", 25)
	down()
	read("after its down file", 24)
	up()
	read("after the migration runs again", 25)
}
