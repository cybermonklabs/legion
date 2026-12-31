package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const taskDefectSinceVersion = 20261228103847

// TestTheTaskDefectSinceMigrationMovesTheFieldAndItsDownRestoresIt holds migration
// 20261228103847: it moves plan_task/fixes_defect from since 23, creatable_since 24 (what
// 20261225092945 stored) to since 24, creatable_since 25, its down file restores 23 and 24, and
// running it again moves the field again. Released schema 23 does not know the field, so the
// stored since must be 24.
func TestTheTaskDefectSinceMigrationMovesTheFieldAndItsDownRestoresIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var migration pgmigrate.Migration
	for _, shipped := range shippedMigrations(t) {
		if shipped.Version == taskDefectSinceVersion {
			migration = shipped
			break
		}
	}
	if migration.Down == "" {
		t.Fatalf("migration %d needs its down file", taskDefectSinceVersion)
	}
	database := openMigratedTestStore(t, migrationBefore(t, taskDefectSinceVersion))
	read := func(when string, since, creatable int) {
		t.Helper()
		var gotSince, gotCreatable int
		if err := database.Pool.QueryRow(ctx, `select (attributes->>'since')::int, (attributes->>'creatable_since')::int
			from graph_nodes where kind = 'attribute' and id = 'plan_task/fixes_defect'`).Scan(&gotSince, &gotCreatable); err != nil {
			t.Fatalf("%s: read plan_task/fixes_defect: %v", when, err)
		}
		if gotSince != since || gotCreatable != creatable {
			t.Errorf("%s: plan_task/fixes_defect has since %d, creatable_since %d; want %d, %d", when, gotSince, gotCreatable, since, creatable)
		}
	}
	up := func() {
		t.Helper()
		if err := database.migrate(ctx, migrationsThrough(t, taskDefectSinceVersion)); err != nil {
			t.Fatalf("apply migration %d: %v", taskDefectSinceVersion, err)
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
				t.Fatalf("run the down file of %d: %v", taskDefectSinceVersion, err)
			}
		}
		if _, err := tx.Exec(ctx, `delete from schema_migrations where version = $1`, taskDefectSinceVersion); err != nil {
			t.Fatalf("remove the recorded version: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the down file: %v", err)
		}
	}
	read("before the migration", 23, 24)
	up()
	read("after the migration", 24, 25)
	down()
	read("after its down file", 23, 24)
	up()
	read("after the migration runs again", 24, 25)

	// A value a later migration set is that migration's: the down file leaves it.
	if _, err := database.Pool.Exec(ctx, `update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', '26'::jsonb)
		where kind = 'attribute' and id = 'plan_task/fixes_defect'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		values ('attribute', 'plan_task/fixes_defect', 'creatable_since', 'value', '26', now(), '{"kind":"system","id":"a-later-migration"}'::jsonb, 0, null, true)`); err != nil {
		t.Fatal(err)
	}
	down()
	read("after its down file under a later creatable_since", 23, 26)
}
