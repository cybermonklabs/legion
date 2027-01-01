package store_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

// The migration that adds workflow_task_slots.merges must change nothing when it runs again, and
// nothing on a database that already holds the column, as one that ran the unreleased draft of
// 20261224235001 holds it (not null, default false): a boot re-applies nothing, but such a database
// reaches this migration with the column in place.
func TestTheSlotMergesMigrationChangesNothingWhereTheColumnStands(t *testing.T) {
	t.Parallel()
	database := store.OpenLatestMigratedTestStore(t)
	migrations, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var up string
	for _, migration := range migrations {
		if migration.Name == "20261226232135_workflow_task_slot_merges.up.sql" {
			up = migration.SQL
		}
	}
	if up == "" {
		t.Fatal("the embedded migrations hold no 20261226232135_workflow_task_slot_merges.up.sql")
	}
	column := func(what string) string {
		t.Helper()
		var shape string
		if err := database.Pool.QueryRow(t.Context(), `
			select data_type || ' nullable=' || is_nullable || ' default=' || coalesce(column_default, 'none')
			from information_schema.columns
			where table_schema = 'public' and table_name = 'workflow_task_slots' and column_name = 'merges'`).Scan(&shape); err != nil {
			t.Fatalf("%s: read the merges column of workflow_task_slots: %v", what, err)
		}
		return shape
	}
	apply := func(what string) {
		t.Helper()
		for _, statement := range pgmigrate.Statements(up) {
			if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		}
	}

	if got := column("after the migrations"); got != "boolean nullable=YES default=none" {
		t.Fatalf("after the migrations the merges column is %q, want a nullable boolean with no default", got)
	}
	apply("run the migration again")
	apply("run the migration a third time")
	if got := column("after running it again"); got != "boolean nullable=YES default=none" {
		t.Fatalf("running the migration again left the merges column %q, want it unchanged", got)
	}

	if _, err := database.Pool.Exec(t.Context(), `
		alter table workflow_task_slots alter column merges set default false, alter column merges set not null`); err != nil {
		t.Fatalf("give the column the draft's shape: %v", err)
	}
	draft := column("in the draft's shape")
	apply("run the migration over the draft's column")
	if got := column("after running it over the draft's column"); got != draft {
		t.Fatalf("the migration changed the draft's merges column from %q to %q, want it unchanged", draft, got)
	}
}
