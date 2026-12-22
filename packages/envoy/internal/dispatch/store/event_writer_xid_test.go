package store

import (
	"context"
	"testing"
	"testing/fstest"
)

// A migration can insert events before it records its version. The runner must assign that
// transaction's xid before its first write, not rely on the version insert at the end.
func TestMigrationTakesAnXIDBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	// Setup commits before the migration. Its recorded set is empty, so the recheck writes no
	// identity fix before the first capture. Neither capture table has a default or a trigger.
	if _, err := database.Pool.Exec(ctx, `
		create table migration_first_write_xid (xid xid8);
		create table migration_assigned_xid (xid xid8);
	`); err != nil {
		t.Fatalf("create the xid capture tables: %v", err)
	}
	set := fstest.MapFS{
		"migrations/0001_capture_xid.up.sql": {Data: []byte(`
			insert into migration_first_write_xid (xid) values (pg_current_xact_id_if_assigned());
			insert into migration_assigned_xid (xid) values (pg_current_xact_id());
		`)},
	}
	if err := database.migrate(ctx, set); err != nil {
		t.Fatalf("migrate with the xid capture: %v", err)
	}
	var first *string
	var assigned string
	if err := database.Pool.QueryRow(ctx, `
		select first_write.xid::text, assigned.xid::text
		from migration_first_write_xid first_write cross join migration_assigned_xid assigned
	`).Scan(&first, &assigned); err != nil {
		t.Fatalf("read the migration's captured xids: %v", err)
	}
	if first == nil {
		t.Fatalf("the first write captured a null xid; the next write captured %s", assigned)
	}
	if *first != assigned {
		t.Fatalf("the first write captured xid %s, the next captured %s; want the same transaction", *first, assigned)
	}
}
