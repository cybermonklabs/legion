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

// The way back of the workspace migration, its .down.sql, leaves the block schema a reader reads
// as the needs migration before it left it, and the up file applies again after it. The store is
// append-only, so the down file deletes no node and no tuple, and the history it appends to
// stays: the reading is the current one, as pmdoc/schemanodes.Read takes it, every supertag and
// attribute node the store holds at any state but gone, and out of each the newest tuple of each
// relation while it asserts and the newest of each value. The test migrates a database through
// the needs migration and reads, migrates it through the workspace migration and reads, runs the
// down file, and reads again: that reading equals the first line for line. Then it deletes the
// workspace version from schema_migrations, as the operator does, applies the up file again, and
// reads once more: that reading equals the second, plan_task's workspace attribute live and tied
// to plan_task again. Control: the second reading differs from the first, so each comparison can
// fail.
func TestTheWorkspaceMigrationsWayBackLeavesTheSchemaAsTheNeedsMigrationLeftIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, planTaskNeedsVersion)
	before := blockSchemaRows(t, ctx, store)
	migrateAbove(t, store, planTaskNeedsVersion, planTaskWorkspaceVersion)
	migrated := blockSchemaRows(t, ctx, store)
	if slices.Equal(migrated, before) {
		t.Fatalf("%s.up.sql left the schema rows as they were, so a comparison with the rollback cannot fail", planTaskWorkspaceMigration)
	}
	const workspaceTie = "relation (attribute,plan_task/workspace,attribute_of,supertag,plan_task)"
	if !slices.Contains(migrated, workspaceTie) {
		t.Fatalf("after %s.up.sql the reading holds no %q:\n%s", planTaskWorkspaceMigration, workspaceTie, strings.Join(migrated, "\n"))
	}
	if _, err := store.Pool.Exec(ctx, readMigrationText(t, planTaskWorkspaceMigration+".down.sql")); err != nil {
		t.Fatalf("run %s.down.sql: %v", planTaskWorkspaceMigration, err)
	}
	if back := blockSchemaRows(t, ctx, store); !slices.Equal(back, before) {
		t.Errorf("%s.down.sql leaves the schema rows other than the needs migration left them\nafter the rollback:\n%s\nafter the needs migration:\n%s",
			planTaskWorkspaceMigration, strings.Join(back, "\n"), strings.Join(before, "\n"))
	}
	if _, err := store.Pool.Exec(ctx, "delete from schema_migrations where version = $1", planTaskWorkspaceVersion); err != nil {
		t.Fatalf("delete the version row of %s after its down file: %v", planTaskWorkspaceMigration, err)
	}
	migrateAbove(t, store, planTaskWorkspaceVersion-1, planTaskWorkspaceVersion)
	if again := blockSchemaRows(t, ctx, store); !slices.Equal(again, migrated) {
		t.Errorf("%s.up.sql applied again after its down file leaves the schema rows other than its first run left them\nafter it again:\n%s\nafter its first run:\n%s",
			planTaskWorkspaceMigration, strings.Join(again, "\n"), strings.Join(migrated, "\n"))
	}
}

// blockSchemaRows reads the block schema as it stands, one line each, in a fixed order: every
// supertag and attribute node the store holds at any state but gone, the relations out of each
// whose newest tuple asserts, and the newest value of each of its attributes, without the seq, the
// moment and the writer of the tuple that states it.
func blockSchemaRows(t *testing.T, ctx context.Context, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(ctx, `
		select 'node ' || row(kind, id, supertag, visibility, state, attributes, made_by, source_event)::text
		from graph_nodes where kind in ('supertag', 'attribute') and state <> 'gone'
		union all
		select 'relation ' || row(from_kind, from_id, kind, to_kind, to_id)::text from (
			select distinct on (t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id)
				t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted
			from graph_tuples t
			join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id and n.state <> 'gone'
			where t.from_kind in ('supertag', 'attribute') and t.to_kind <> 'value'
			order by t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.seq desc
		) newest_relation where asserted
		union all
		select 'value ' || row(from_kind, from_id, kind, to_id, asserted)::text from (
			select distinct on (t.from_kind, t.from_id, t.kind)
				t.from_kind, t.from_id, t.kind, t.to_id, t.asserted
			from graph_tuples t
			join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id and n.state <> 'gone'
			where t.from_kind in ('supertag', 'attribute') and t.to_kind = 'value'
			order by t.from_kind, t.from_id, t.kind, t.seq desc
		) newest_value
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
