package store

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const heldUndecidedInputVersion = 20261214193336

func TestHeldUndecidedInputMigrationWidensBothReasonChecksWithoutRewritingAHold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, heldUndecidedInputVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into session_holds (session_id, held_count, held_reason) values
			('record', 2, 'record_unsaved'), ('behind', 3, 'behind_undecided'), ('output', 1, 'output_unsaved');
		insert into messages (id, author, body, target) values
			('00000000-0000-4000-8000-000000000051', '{"kind":"user","id":"alice"}', 'A held Send', 'session:record');
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, held_reason, held_at) values
			('00000000-0000-4000-8000-000000000051', 1, 'steer', 'record', 'sent', 'record_unsaved', now()),
			('00000000-0000-4000-8000-000000000051', 2, 'steer', 'behind', 'sent', 'behind_undecided', now()),
			('00000000-0000-4000-8000-000000000051', 3, 'steer', 'input', 'sent', null, null);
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
	const (
		attemptInput    = `update message_deliveries set held_reason = 'undecided_input', held_at = now() where attempt = 3`
		sessionInput    = `insert into session_holds (session_id, held_count, held_reason) values ('input', 1, 'undecided_input')`
		sessionCombined = `update session_holds set held_reason = 'output_and_messages' where session_id = 'output'`
	)
	refused(attemptInput, "message_delivery_held_reason_valid")
	refused(sessionInput, "session_holds_held_reason_check")
	refused(sessionCombined, "session_holds_held_reason_check")
	before := read()
	up, err := migrationFiles.ReadFile("migrations/20261214193336_held_undecided_input.up.sql")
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
	if want := []string{"message_deliveries:AccessExclusiveLock", "session_holds:AccessExclusiveLock"}; !slices.Equal(locks, want) {
		t.Fatalf("locks above ACCESS SHARE = %v, want %v", locks, want)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the lock probe: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, heldUndecidedInputVersion)); err != nil {
		t.Fatalf("migrate held undecided input: %v", err)
	}
	if after := read(); after != before {
		t.Fatalf("migration rewrote existing holds: before=%s after=%s", before, after)
	}
	for _, statement := range []string{attemptInput, sessionInput, sessionCombined} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s after the migration: %v", statement, err)
		}
	}
	refused(`update message_deliveries set held_reason = 'output_and_messages' where attempt = 3`, "message_delivery_held_reason_valid")
	refused(`update message_deliveries set held_reason = 'output_unsaved' where attempt = 3`, "message_delivery_held_reason_valid")
	refused(`update session_holds set held_reason = 'unknown' where session_id = 'input'`, "session_holds_held_reason_check")
}

// migrationRecorded is whether schema_migrations records version, as a runner reads it.
func migrationRecorded(t *testing.T, store *Store, version int) bool {
	t.Helper()
	var recorded bool
	if err := store.Pool.QueryRow(t.Context(), `select exists(select 1 from schema_migrations where version = $1)`, version).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	return recorded
}

// rollback reads the rollback script of migration stem, which an operator runs by hand.
func rollback(t *testing.T, stem string) string {
	t.Helper()
	down, err := migrationFiles.ReadFile("migrations/" + stem + ".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(down)
}

// requireRollbackWaits runs down while the later migration that replaces its check again is
// recorded, and requires its refusal naming that migration, with read's state and both records
// left as they were.
func requireRollbackWaits(t *testing.T, store *Store, down string, own, later int, read func() string) {
	t.Helper()
	before := read()
	_, err := store.Pool.Exec(t.Context(), down)
	var failure *pgconn.PgError
	if !errors.As(err, &failure) || failure.Code != "P0001" || !strings.Contains(failure.Message, strconv.Itoa(later)) {
		t.Fatalf("rollback of %d while %d is recorded: %v, want SQLSTATE P0001 naming %d", own, later, err, later)
	}
	if after := read(); after != before {
		t.Fatalf("refused rollback of %d changed held facts: before=%s after=%s", own, before, after)
	}
	if !migrationRecorded(t, store, own) || !migrationRecorded(t, store, later) {
		t.Fatalf("refused rollback of %d lost a migration record", own)
	}
}

// The rollback waits for 20261214211525's, which replaces the attempt check again: run first, it
// would leave that migration recorded with its widening gone, never applied again. The holds fit
// the checks it would put back, so only that order refuses it. After that rollback, it refuses
// while an attempt or a session holds undecided_input, or a session output_and_messages, keeping
// its record; once they drain it narrows both checks and deletes its record, and the next boot
// applies the migration again.
func TestHeldUndecidedInputRollbackUndoesOnlyAfterTheLaterWideningAndItsHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, heldAwaitingTakeVersion)
	if _, err := store.Pool.Exec(ctx, `
		insert into session_holds (session_id, held_count, held_reason) values
			('input', 1, 'record_unsaved'), ('combined', 2, 'output_unsaved');
		insert into messages (id, author, body, target) values
			('00000000-0000-4000-8000-000000000052', '{"kind":"user","id":"alice"}', 'A held Send', 'session:input');
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, held_reason, held_at) values
			('00000000-0000-4000-8000-000000000052', 1, 'steer', 'input', 'sent', 'behind_undecided', now());
	`); err != nil {
		t.Fatalf("seed holds: %v", err)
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
	down := rollback(t, "20261214193336_held_undecided_input")
	requireRollbackWaits(t, store, down, heldUndecidedInputVersion, heldAwaitingTakeVersion, read)
	if _, err := store.Pool.Exec(ctx, rollback(t, "20261214211525_held_awaiting_take")); err != nil {
		t.Fatalf("roll back the later widening: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		update message_deliveries set held_reason = 'undecided_input';
		update session_holds set held_reason = case session_id when 'input' then 'undecided_input' else 'output_and_messages' end;
	`); err != nil {
		t.Fatalf("hold the undecided input: %v", err)
	}
	refused(down, "message_delivery_held_reason_valid")
	if _, err := store.Pool.Exec(ctx, `update message_deliveries set held_reason = 'behind_undecided'`); err != nil {
		t.Fatalf("drain the attempt's undecided input: %v", err)
	}
	refused(down, "session_holds_held_reason_check")
	if !migrationRecorded(t, store, heldUndecidedInputVersion) {
		t.Fatal("refused rollback lost its migration record")
	}
	if _, err := store.Pool.Exec(ctx, `update session_holds set held_reason = case session_id when 'input' then 'record_unsaved' else 'output_unsaved' end`); err != nil {
		t.Fatalf("drain the sessions' undecided input: %v", err)
	}
	before := read()
	if _, err := store.Pool.Exec(ctx, down); err != nil {
		t.Fatalf("roll back after the holds drained: %v", err)
	}
	if after := read(); after != before {
		t.Fatalf("rollback rewrote remaining holds: before=%s after=%s", before, after)
	}
	if migrationRecorded(t, store, heldUndecidedInputVersion) {
		t.Fatal("rollback kept its migration record")
	}
	const (
		attemptInput    = `update message_deliveries set held_reason = 'undecided_input'`
		sessionInput    = `update session_holds set held_reason = 'undecided_input' where session_id = 'input'`
		sessionCombined = `update session_holds set held_reason = 'output_and_messages' where session_id = 'combined'`
	)
	refused(attemptInput, "message_delivery_held_reason_valid")
	refused(sessionInput, "session_holds_held_reason_check")
	refused(sessionCombined, "session_holds_held_reason_check")
	if err := store.migrate(ctx, migrationsThrough(t, heldAwaitingTakeVersion)); err != nil {
		t.Fatalf("reapply after the rollbacks: %v", err)
	}
	for _, statement := range []string{attemptInput, sessionInput, sessionCombined} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s after reapplying: %v", statement, err)
		}
	}
}
