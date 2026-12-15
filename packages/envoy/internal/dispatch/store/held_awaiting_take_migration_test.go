package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const heldAwaitingTakeVersion = 20261214211525

func TestHeldAwaitingTakeMigrationWidensTheAttemptCheckAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, heldAwaitingTakeVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into messages (id, author, body, target) values
			('00000000-0000-4000-8000-000000000071', '{"kind":"user","id":"alice"}', 'A held Send', 'session:behind');
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, held_reason, held_at) values
			('00000000-0000-4000-8000-000000000071', 1, 'steer', 'behind', 'sent', 'behind_undecided', now()),
			('00000000-0000-4000-8000-000000000071', 2, 'steer', 'behind', 'sent', 'undecided_input', now());
	`); err != nil {
		t.Fatalf("seed existing holds: %v", err)
	}
	read := func() string {
		var state string
		if err := store.Pool.QueryRow(ctx, `select jsonb_agg(d order by attempt)::text from message_deliveries d`).Scan(&state); err != nil {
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
	const (
		attemptAwaiting = `update message_deliveries set held_reason = 'awaiting_take' where attempt = 1`
		sessionAwaiting = `insert into session_holds (session_id, held_count, held_reason) values ('behind', 1, 'awaiting_take')`
	)
	refused(attemptAwaiting, "message_delivery_held_reason_valid")
	before := read()
	up, err := migrationFiles.ReadFile("migrations/20261214211525_held_awaiting_take.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, string(up)); err != nil {
		t.Fatalf("apply the migration before its commit: %v", err)
	}
	var locks []string
	if err := tx.QueryRow(ctx, `select array_agg(c.relname || ':' || l.mode order by c.relname, l.mode)
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.database = (select oid from pg_database where datname = current_database())
		and c.relkind in ('r', 'p') and c.relnamespace = current_schema()::regnamespace
		and l.mode <> 'AccessShareLock'`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if want := []string{"message_deliveries:AccessExclusiveLock"}; !slices.Equal(locks, want) {
		t.Fatalf("locks above ACCESS SHARE = %v, want %v", locks, want)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the lock probe: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, heldAwaitingTakeVersion)); err != nil {
		t.Fatalf("migrate held awaiting take: %v", err)
	}
	if after := read(); after != before {
		t.Fatalf("migration rewrote existing holds: before=%s after=%s", before, after)
	}
	if _, err := store.Pool.Exec(ctx, attemptAwaiting); err != nil {
		t.Fatalf("%s after the migration: %v", attemptAwaiting, err)
	}
	refused(sessionAwaiting, "session_holds_held_reason_check")
	refused(`update message_deliveries set held_reason = 'output_unsaved' where attempt = 2`, "message_delivery_held_reason_valid")
}

// The rollback refuses while an attempt holds awaiting_take, keeping its record; once the hold
// clears it narrows the attempt check back to 20261214193336's reasons and deletes its record, and
// the next boot applies the migration again.
func TestHeldAwaitingTakeRollbackWaitsForItsHoldsAndIsAppliedAgainAfter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, heldAwaitingTakeVersion)
	if _, err := store.Pool.Exec(ctx, `
		insert into messages (id, author, body, target) values
			('00000000-0000-4000-8000-000000000072', '{"kind":"user","id":"alice"}', 'A held Send', 'session:behind');
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, held_reason, held_at) values
			('00000000-0000-4000-8000-000000000072', 1, 'steer', 'behind', 'sent', 'awaiting_take', now()),
			('00000000-0000-4000-8000-000000000072', 2, 'steer', 'behind', 'sent', 'undecided_input', now());
	`); err != nil {
		t.Fatalf("seed an awaiting take hold: %v", err)
	}
	read := func() string {
		var state string
		if err := store.Pool.QueryRow(ctx, `select jsonb_agg(d order by attempt)::text from message_deliveries d`).Scan(&state); err != nil {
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
	down := rollback(t, "20261214211525_held_awaiting_take")
	before := read()
	refused(down, "message_delivery_held_reason_valid")
	if after := read(); after != before {
		t.Fatalf("refused rollback changed held facts: before=%s after=%s", before, after)
	}
	if !migrationRecorded(t, store, heldAwaitingTakeVersion) {
		t.Fatal("refused rollback lost its migration record")
	}
	if _, err := store.Pool.Exec(ctx, `update message_deliveries set held_reason = 'behind_undecided' where attempt = 1`); err != nil {
		t.Fatalf("clear the awaiting take hold: %v", err)
	}
	before = read()
	if _, err := store.Pool.Exec(ctx, down); err != nil {
		t.Fatalf("roll back after the hold cleared: %v", err)
	}
	if after := read(); after != before {
		t.Fatalf("rollback rewrote remaining holds: before=%s after=%s", before, after)
	}
	if migrationRecorded(t, store, heldAwaitingTakeVersion) {
		t.Fatal("rollback kept its migration record")
	}
	const attemptAwaiting = `update message_deliveries set held_reason = 'awaiting_take' where attempt = 1`
	refused(attemptAwaiting, "message_delivery_held_reason_valid")
	if err := store.migrate(ctx, migrationsThrough(t, heldAwaitingTakeVersion)); err != nil {
		t.Fatalf("reapply held awaiting take: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, attemptAwaiting); err != nil {
		t.Fatalf("%s after reapplying: %v", attemptAwaiting, err)
	}
}
