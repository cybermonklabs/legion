package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
)

// dropUserThreadsReadThroughBakVersion drops user_threads_readthrough_bak_20261105, a copy of
// user_threads' login, thread_id and read_through that a person made by hand on one deployment's
// database, which no migration makes.
const dropUserThreadsReadThroughBakVersion = 20261217054951

// TestMigrationDropsTheHandMadeCopyOfUserThreads runs the shipped files over two databases at the
// schema the release before this one carried: one that holds the copy, as the deployment's does,
// and one that never held it, as every database the migrations alone made. After the migration
// neither holds the copy, both record the migration's version, and user_threads keeps its rows.
func TestMigrationDropsTheHandMadeCopyOfUserThreads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held bool
	}{
		{"a database that holds the copy", true},
		{"a database that never held the copy", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openMigratedTestStore(t, dropUserThreadsReadThroughBakVersion-1)

			if _, err := store.Pool.Exec(ctx, `
				insert into user_threads (login, thread_id, kind, project_key, read_through)
				values ('ada@example.com', '9b2f7c1e-4a51-4d2b-8c0e-3f6a1d2e5b70', 'comment', 'ACME', '2026-11-05T09:00:00Z')`); err != nil {
				t.Fatalf("seed a user_threads row: %v", err)
			}
			if row.held {
				// The copy as the deployment holds it: user_threads' three columns, made by hand
				// outside the migrations, by the login the runner migrates as.
				if _, err := store.Pool.Exec(ctx, `
					create table public.user_threads_readthrough_bak_20261105 as
					select login, thread_id, read_through from user_threads`); err != nil {
					t.Fatalf("make the copy by hand: %v", err)
				}
				// The negative control of the check below, inside this one run: the copy is here
				// with its row before the migration, so its absence after it is the migration's
				// doing and not a table that never existed.
				var copied int
				if err := store.Pool.QueryRow(ctx, `select count(*) from public.user_threads_readthrough_bak_20261105`).Scan(&copied); err != nil {
					t.Fatalf("count the copy's rows at %d: %v", dropUserThreadsReadThroughBakVersion-1, err)
				}
				if copied != 1 {
					t.Fatalf("the copy holds %d rows at %d, want the 1 row user_threads holds", copied, dropUserThreadsReadThroughBakVersion-1)
				}
			}

			if err := store.migrate(ctx, migrationsThrough(t, dropUserThreadsReadThroughBakVersion)); err != nil {
				t.Fatalf("migrate to %d: %v", dropUserThreadsReadThroughBakVersion, err)
			}

			var copyExists bool
			if err := store.Pool.QueryRow(ctx, `select to_regclass('public.user_threads_readthrough_bak_20261105') is not null`).Scan(&copyExists); err != nil {
				t.Fatalf("read the catalog at %d: %v", dropUserThreadsReadThroughBakVersion, err)
			}
			if copyExists {
				t.Errorf("to_regclass('public.user_threads_readthrough_bak_20261105') is not null after %d, want the copy gone", dropUserThreadsReadThroughBakVersion)
			}

			var recorded bool
			if err := store.Pool.QueryRow(ctx, `select exists (select 1 from schema_migrations where version = $1)`, dropUserThreadsReadThroughBakVersion).Scan(&recorded); err != nil {
				t.Fatalf("read schema_migrations: %v", err)
			}
			if !recorded {
				t.Errorf("schema_migrations records no version %d, want the migration applied", dropUserThreadsReadThroughBakVersion)
			}

			var kept int
			if err := store.Pool.QueryRow(ctx, `select count(*) from user_threads where login = 'ada@example.com'`).Scan(&kept); err != nil {
				t.Fatalf("count user_threads' rows after %d: %v", dropUserThreadsReadThroughBakVersion, err)
			}
			if kept != 1 {
				t.Errorf("user_threads holds %d of the seeded rows after %d, want 1: the migration drops the copy alone", kept, dropUserThreadsReadThroughBakVersion)
			}
		})
	}
}

// TestMigrationRefusesToDropTheCopyWhereAnObjectDependsOnIt: the drop names no cascade, so where an
// object depends on the copy, as a view a person made beside it would, the migration refuses, and
// the boot with it, rather than drop that object too. The copy and the view stay, and the version
// is not recorded, so a later boot tries the migration again.
func TestMigrationRefusesToDropTheCopyWhereAnObjectDependsOnIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, dropUserThreadsReadThroughBakVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		create table public.user_threads_readthrough_bak_20261105 (login text, thread_id uuid, read_through timestamptz);
		create view public.user_threads_readthrough_bak_logins as select login from public.user_threads_readthrough_bak_20261105`); err != nil {
		t.Fatalf("make the copy and a view of it by hand: %v", err)
	}

	err := store.migrate(ctx, migrationsThrough(t, dropUserThreadsReadThroughBakVersion))
	// The drop has no cascade, so Postgres refuses it for the view: dependent_objects_still_exist.
	if !ReadSQLState(err).Is(pgerrcode.DependentObjectsStillExist) {
		t.Errorf("migrate to %d over a copy a view depends on = %v, want the drop refused with SQLSTATE %s rather than cascade to the view", dropUserThreadsReadThroughBakVersion, err, pgerrcode.DependentObjectsStillExist)
	}

	for _, relation := range []string{"public.user_threads_readthrough_bak_20261105", "public.user_threads_readthrough_bak_logins"} {
		var exists bool
		if err := store.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, relation).Scan(&exists); err != nil {
			t.Fatalf("read the catalog for %s: %v", relation, err)
		}
		if !exists {
			t.Errorf("%s is gone after the migration to %d, want it kept where the drop is refused", relation, dropUserThreadsReadThroughBakVersion)
		}
	}

	var recorded bool
	if err := store.Pool.QueryRow(ctx, `select exists (select 1 from schema_migrations where version = $1)`, dropUserThreadsReadThroughBakVersion).Scan(&recorded); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if recorded {
		t.Errorf("schema_migrations records version %d after the drop was refused, want it unrecorded so a later boot tries the migration again", dropUserThreadsReadThroughBakVersion)
	}
}
