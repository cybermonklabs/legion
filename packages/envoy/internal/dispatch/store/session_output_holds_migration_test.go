package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const sessionOutputHoldsVersion = 20261214042049

func TestSessionOutputHoldsMigrationPreservesAttemptReasonsAndRollbackBoundary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, sessionOutputHoldsVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into session_holds (session_id, held_count, held_reason) values
			('record', 2, 'record_unsaved'), ('behind', 3, 'behind_undecided');
		insert into messages (id, author, body, target) values
			('00000000-0000-4000-8000-000000000049', '{"kind":"user","id":"alice"}', 'A held Send', 'session:record');
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, held_reason, held_at) values
			('00000000-0000-4000-8000-000000000049', 1, 'steer', 'record', 'sent', 'record_unsaved', now()),
			('00000000-0000-4000-8000-000000000049', 2, 'steer', 'behind', 'sent', 'behind_undecided', now());
	`); err != nil {
		t.Fatalf("seed existing holds: %v", err)
	}
	read := func() string {
		var state string
		if err := store.Pool.QueryRow(ctx, `select jsonb_build_object(
			'sessions', (select jsonb_agg(h order by session_id) from session_holds h),
			'attempts', (select jsonb_agg(d order by attempt) from message_deliveries d))::text`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	refused := func(statement, constraint string) {
		t.Helper()
		_, err := store.Pool.Exec(ctx, statement)
		var failure *pgconn.PgError
		if !errors.As(err, &failure) || failure.Code != "23514" || failure.ConstraintName != constraint {
			t.Fatalf("%s: %v, want SQLSTATE 23514 naming %s", statement, err, constraint)
		}
	}
	const output = `insert into session_holds (session_id, held_count, held_reason) values ('output', 1, 'output_unsaved')`
	refused(output, "session_holds_held_reason_check")
	before := read()
	up, err := migrationFiles.ReadFile("migrations/20261214042049_session_output_holds.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, string(up)); err != nil {
		t.Fatalf("apply output migration before its commit: %v", err)
	}
	var locks []string
	if err := tx.QueryRow(ctx, `select array_agg(c.relname || ':' || l.mode order by c.relname, l.mode)
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.database = (select oid from pg_database where datname = current_database())
		and l.relation in ('session_holds'::regclass, 'message_deliveries'::regclass)`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if len(locks) != 1 || locks[0] != "session_holds:AccessExclusiveLock" {
		t.Fatalf("held metadata locks = %v, want only session_holds:AccessExclusiveLock", locks)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the lock probe: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, sessionOutputHoldsVersion)); err != nil {
		t.Fatalf("migrate session output holds: %v", err)
	}
	if after := read(); after != before {
		t.Fatalf("migration rewrote existing holds: before=%s after=%s", before, after)
	}
	if _, err := store.Pool.Exec(ctx, output); err != nil {
		t.Fatalf("persist a session output hold: %v", err)
	}
	var reason string
	var count int
	if err := store.Pool.QueryRow(ctx, `select held_count, held_reason from session_holds where session_id = 'output'`).Scan(&count, &reason); err != nil || count != 1 || reason != "output_unsaved" {
		t.Fatalf("read session output hold: count=%d reason=%q err=%v", count, reason, err)
	}
	refused(`update message_deliveries set held_reason = 'output_unsaved'`, "message_delivery_held_reason_valid")
	refused(`update session_holds set held_reason = 'unknown' where session_id = 'output'`, "session_holds_held_reason_check")
	down, err := migrationFiles.ReadFile("migrations/20261214042049_session_output_holds.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	before = read()
	refused(string(down), "session_holds_held_reason_check")
	if after := read(); after != before {
		t.Fatalf("refused rollback changed held facts: before=%s after=%s", before, after)
	}
	var recorded bool
	if err := store.Pool.QueryRow(ctx, `select exists(select 1 from schema_migrations where version = $1)`, sessionOutputHoldsVersion).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("refused rollback lost its migration record: recorded=%v err=%v", recorded, err)
	}
	if _, err := store.Pool.Exec(ctx, `update session_holds set held_reason = 'record_unsaved' where session_id = 'output'`); err != nil {
		t.Fatalf("drain only the output contribution: %v", err)
	}
	before = read()
	if _, err := store.Pool.Exec(ctx, string(down)); err != nil {
		t.Fatalf("roll back after output drained: %v", err)
	}
	if after := read(); after != before {
		t.Fatalf("rollback rewrote remaining holds: before=%s after=%s", before, after)
	}
	if err := store.Pool.QueryRow(ctx, `select exists(select 1 from schema_migrations where version = $1)`, sessionOutputHoldsVersion).Scan(&recorded); err != nil || recorded {
		t.Fatalf("rollback kept its migration record: recorded=%v err=%v", recorded, err)
	}
	refused(`update session_holds set held_reason = 'output_unsaved' where session_id = 'output'`, "session_holds_held_reason_check")
	refused(`update message_deliveries set held_reason = 'output_unsaved'`, "message_delivery_held_reason_valid")
	if err := store.migrate(ctx, migrationsThrough(t, sessionOutputHoldsVersion)); err != nil {
		t.Fatalf("reapply session output holds: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `update session_holds set held_reason = 'output_unsaved' where session_id = 'output'`); err != nil {
		t.Fatalf("session output hold after reapplying: %v", err)
	}
}

// The rollback waits for 20261214193336's, which replaces the session check again: run first, it
// would leave that migration recorded with its widening gone, never applied again. The holds here
// fit the check it would put back, so only that order refuses it. Rolled back in order, each
// undoes its own widening, and the next boot applies both again.
func TestSessionOutputHoldsRollbackWaitsForTheLaterWideningsRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, heldUndecidedInputVersion)
	if _, err := store.Pool.Exec(ctx, `insert into session_holds (session_id, held_count, held_reason) values ('record', 1, 'record_unsaved')`); err != nil {
		t.Fatalf("seed a session hold: %v", err)
	}
	read := func() string {
		var state string
		if err := store.Pool.QueryRow(ctx, `select jsonb_agg(h order by session_id)::text from session_holds h`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	const input = `insert into session_holds (session_id, held_count, held_reason) values ('input', 1, 'undecided_input')`
	down := rollback(t, "20261214042049_session_output_holds")
	requireRollbackWaits(t, store, down, sessionOutputHoldsVersion, heldUndecidedInputVersion, read)
	if _, err := store.Pool.Exec(ctx, input); err != nil {
		t.Fatalf("the later widening after the refused rollback: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `delete from session_holds`); err != nil {
		t.Fatalf("drain the session holds: %v", err)
	}
	for _, earlier := range []string{rollback(t, "20261214193336_held_undecided_input"), down} {
		if _, err := store.Pool.Exec(ctx, earlier); err != nil {
			t.Fatalf("roll back in order: %v", err)
		}
	}
	if migrationRecorded(t, store, heldUndecidedInputVersion) || migrationRecorded(t, store, sessionOutputHoldsVersion) {
		t.Fatal("a rollback kept its migration record")
	}
	if err := store.migrate(ctx, migrationsThrough(t, heldUndecidedInputVersion)); err != nil {
		t.Fatalf("reapply both migrations: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, input+`, ('output', 1, 'output_unsaved')`); err != nil {
		t.Fatalf("both widenings after reapplying: %v", err)
	}
}
