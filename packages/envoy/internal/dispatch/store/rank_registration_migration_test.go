package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The capability migration must commit while an earlier build's registry read remains open,
// without taking any lock on server_processes or making a later registry reader wait for it.
func TestRankRegistrationMigrationDoesNotBlockRegistryReaders(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const version = 20261208092733
	const name = "20261208092733_server_process_rank_lock_order.up.sql"
	sql, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatalf("read the embedded rank registration migration: %v", err)
	}
	database := openMigratedTestStore(t, version-1)
	var absent bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.server_process_rank_lock_order') is null`).Scan(&absent); err != nil || !absent {
		t.Fatalf("rank registration table absent before its migration = %t, %v; want true, nil", absent, err)
	}

	reader, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the earlier build's registry reader: %v", err)
	}
	defer reader.Rollback(context.Background())
	var before int64
	if err := reader.QueryRow(ctx, `select count(*) from server_processes`).Scan(&before); err != nil {
		t.Fatalf("read the registry before migration: %v", err)
	}
	var readerPID int32
	if err := reader.QueryRow(ctx, `select pg_backend_pid()`).Scan(&readerPID); err != nil {
		t.Fatalf("read the earlier reader's backend: %v", err)
	}
	requireReaderHeld := func() {
		t.Helper()
		var held bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks
			where pid = $1 and locktype = 'relation' and granted and mode = 'AccessShareLock'
				and database = (select oid from pg_database where datname = current_database())
				and relation = 'public.server_processes'::regclass)`, readerPID).Scan(&held); err != nil || !held {
			t.Fatalf("earlier reader holds ACCESS SHARE on server_processes = %t, %v; want true, nil", held, err)
		}
	}
	requireReaderHeld()

	migration, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rank registration migration: %v", err)
	}
	defer migration.Rollback(context.Background())
	// This bounds a wrong migration's lock wait, not how long a correct migration may run.
	if _, err := migration.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
		t.Fatalf("bound the migration's lock waits: %v", err)
	}
	if _, err := migration.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("apply %s while the registry reader remains held: %v", name, err)
	}
	var lockedRegistry bool
	if err := migration.QueryRow(ctx, `select exists (select from pg_locks
		where pid = pg_backend_pid() and locktype = 'relation'
			and database = (select oid from pg_database where datname = current_database())
			and relation = 'public.server_processes'::regclass)`).Scan(&lockedRegistry); err != nil || lockedRegistry {
		t.Fatalf("migration takes a lock on server_processes = %t, %v; want false, nil", lockedRegistry, err)
	}
	if err := migration.Commit(ctx); err != nil {
		t.Fatalf("commit %s while the registry reader remains held: %v", name, err)
	}
	requireReaderHeld()

	later, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a later registry reader: %v", err)
	}
	defer later.Rollback(context.Background())
	if _, err := later.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
		t.Fatalf("bound the later reader's lock waits: %v", err)
	}
	var after int64
	if err := later.QueryRow(ctx, `select count(*) from server_processes`).Scan(&after); err != nil {
		t.Fatalf("read the registry after migration with the earlier reader still held: %v", err)
	}
	if after != before {
		t.Fatalf("registry rows after migration = %d, want unchanged %d", after, before)
	}
	var registrations int64
	if err := later.QueryRow(ctx, `select count(*) from server_process_rank_lock_order`).Scan(&registrations); err != nil || registrations != 0 {
		t.Fatalf("committed rank registration table rows = %d, %v; want 0, nil", registrations, err)
	}
}
