package store

import (
	"errors"
	"slices"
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
