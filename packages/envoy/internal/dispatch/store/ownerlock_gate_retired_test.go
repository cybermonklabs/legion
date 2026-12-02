package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestTheOwnerLockReadsNoFleetAndTakesNoGate(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	t.Run("function definition", func(t *testing.T) {
		var definition string
		if err := database.Pool.QueryRow(t.Context(), `
			select pg_get_functiondef('public.owner_lock(text,integer,text[],double precision,double precision)'::regprocedure)
		`).Scan(&definition); err != nil {
			t.Fatalf("read owner_lock's definition: %v", err)
		}
		for _, forbidden := range []string{"owner_lock_fleet", "server_processes", "owner_lock_legacy_mark", "pg_try_advisory_xact_lock_shared"} {
			if strings.Contains(strings.ToLower(definition), forbidden) {
				t.Errorf("owner_lock's definition still names %s", forbidden)
			}
		}
	})
	t.Run("retired objects", func(t *testing.T) {
		rows, err := database.Pool.Query(t.Context(), `
			select proname from pg_proc join pg_namespace on pg_namespace.oid = pronamespace
			where nspname = 'public' and proname in ('owner_lock_fleet', 'owner_lock_fleet_read',
				'owner_lock_legacy_arrival', 'owner_lock_legacy_registration')
			order by proname`)
		if err != nil {
			t.Fatalf("look up retired fleet functions: %v", err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read retired fleet functions: %v", err)
		}
		for _, name := range names {
			t.Errorf("public.%s still exists", name)
		}
		var exists bool
		if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.owner_lock_legacy_mark') is not null`).Scan(&exists); err != nil {
			t.Fatalf("look up the legacy mark table: %v", err)
		}
		if exists {
			t.Error("public.owner_lock_legacy_mark still exists")
		}
	})
	t.Run("held gate", func(t *testing.T) {
		ctx := t.Context()
		if _, err := database.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('TEST', 'Test project', 'alice@example.com');
			insert into issues (key, number, project_key, rank, title, created_by)
			values ('TEST-1', 1, 'TEST', 'a', 'Issue', '{}')`); err != nil {
			t.Fatalf("seed the issue to lock: %v", err)
		}
		gate, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the old gate holder: %v", err)
		}
		t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
		// The legacy SQL uses 1331121735 (0x4F574E47). Its shared try fails while this
		// transaction holds the gate, so at the base LockOwner takes the issue row.
		if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(1331121735, 0)`); err != nil {
			t.Fatalf("hold the old gate exclusively: %v", err)
		}

		writer, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the owner lock holder: %v", err)
		}
		t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
		lockCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		const issue = "TEST-1"
		if err := LockOwner(lockCtx, writer, IssueOwner(issue)); err != nil {
			t.Fatalf("LockOwner did not return with the old gate held: %v", err)
		}
		var key string
		if err := database.Pool.QueryRow(ctx, `select key from issues where key = $1 for no key update nowait`, issue).Scan(&key); err != nil {
			t.Fatalf("a third session could not lock %s's row while LockOwner and the old gate were held: %v", issue, err)
		}
	})
}
