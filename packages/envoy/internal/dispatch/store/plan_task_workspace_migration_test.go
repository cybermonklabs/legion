package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const (
	// planTaskNeedsVersion is the migration that reads plan_task's issue-tree needs at block
	// schema 21, the last schema raise before the workspace migration.
	planTaskNeedsVersion = 20261222135742
	// planTaskWorkspaceMigration is the migration that reads plan_task's workspace at block
	// schema 22, by its file name without the direction.
	planTaskWorkspaceMigration = "20261222142100_graph_supertags_plan_task_workspace"
	planTaskWorkspaceVersion   = 20261222142100
)

// The way back of the workspace migration, its .down.sql, leaves the block schema's nodes and
// tuples as the needs migration before it left them. The test migrates a database through the
// needs migration and reads every supertag and attribute node and every tuple of one, migrates it
// through the workspace migration, runs the down file, and reads them again: the two readings are
// equal row for row. Control: the reading between the up file and the down file differs from the
// first, so the comparison can fail.
func TestTheWorkspaceMigrationsWayBackLeavesTheSchemaAsTheNeedsMigrationLeftIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, planTaskNeedsVersion)
	before := blockSchemaRows(t, ctx, store)
	migrateAbove(t, store, planTaskNeedsVersion, planTaskWorkspaceVersion)
	if migrated := blockSchemaRows(t, ctx, store); slices.Equal(migrated, before) {
		t.Fatalf("%s.up.sql left the schema rows as they were, so a comparison with the rollback cannot fail", planTaskWorkspaceMigration)
	}
	if _, err := store.Pool.Exec(ctx, readMigrationText(t, planTaskWorkspaceMigration+".down.sql")); err != nil {
		t.Fatalf("run %s.down.sql: %v", planTaskWorkspaceMigration, err)
	}
	if back := blockSchemaRows(t, ctx, store); !slices.Equal(back, before) {
		t.Errorf("%s.down.sql leaves the schema rows other than the needs migration left them\nafter the rollback:\n%s\nafter the needs migration:\n%s",
			planTaskWorkspaceMigration, strings.Join(back, "\n"), strings.Join(before, "\n"))
	}
}

// blockSchemaRows reads every supertag and attribute node and every tuple whose source is one, one
// line each, in a fixed order.
func blockSchemaRows(t *testing.T, ctx context.Context, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(ctx, `
		select 'node ' || row(kind, id, supertag, visibility, state, attributes, made_by, source_event)::text
		from graph_nodes where kind in ('supertag', 'attribute')
		union all
		select 'tuple ' || row(from_kind, from_id, kind, to_kind, to_id, who, source_event, asserted, seq)::text
		from graph_tuples where from_kind in ('supertag', 'attribute')
		order by 1`)
	if err != nil {
		t.Fatalf("read the block schema's nodes and tuples: %v", err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan a block schema row: %v", err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block schema's nodes and tuples: %v", err)
	}
	if len(read) == 0 {
		t.Fatal("the store holds no supertag or attribute node, so the comparison would pass on nothing")
	}
	return read
}
