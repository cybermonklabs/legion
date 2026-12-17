package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const deliveryHandoffVersion = 20261217003000

// The migration adds handoff, handed_over_at and taken to every attempt as null, rewriting none,
// under ACCESS EXCLUSIVE on message_deliveries alone, and checks every later write: a handoff is
// pending or recorded, recorded exactly when it has a time, a take report rides only on a taken
// receipt and names a known reason, and taken is a receipt the check takes.
func TestDeliveryHandoffMigrationAddsTheColumnsWithoutRewritingAnAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, deliveryHandoffVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into messages (id, author, body, target) values
			('00000000-0000-4000-8000-000000000081', '{"kind":"user","id":"alice"}', 'A Send', 'session:input');
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, write_receipt, written_at) values
			('00000000-0000-4000-8000-000000000081', 1, 'steer', 'input', 'sent', 'pending', null),
			('00000000-0000-4000-8000-000000000081', 2, 'steer', 'input', 'sent', 'written', now());
	`); err != nil {
		t.Fatalf("seed existing attempts: %v", err)
	}
	read := func() string {
		var state string
		if err := store.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(d) - 'handoff' - 'handed_over_at' - 'taken' order by attempt)::text
			from message_deliveries d`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := read()
	up, err := migrationFiles.ReadFile("migrations/20261217003000_delivery_handoff.up.sql")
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
	if err := store.migrate(ctx, migrationsThrough(t, deliveryHandoffVersion)); err != nil {
		t.Fatalf("migrate delivery handoff: %v", err)
	}
	if after := read(); after != before {
		t.Fatalf("migration rewrote existing attempts: before=%s after=%s", before, after)
	}
	var unset int
	if err := store.Pool.QueryRow(ctx, `select count(*) from message_deliveries
		where handoff is null and handed_over_at is null and taken is null`).Scan(&unset); err != nil || unset != 2 {
		t.Fatalf("attempts with no handoff and no take = %d, %v; want both", unset, err)
	}
	refused := func(statement, constraint string) {
		t.Helper()
		_, err := store.Pool.Exec(ctx, statement)
		var failure *pgconn.PgError
		if !errors.As(err, &failure) || failure.Code != "23514" || failure.ConstraintName != constraint {
			t.Fatalf("%s: %v, want SQLSTATE 23514 naming %s", statement, err, constraint)
		}
	}
	for _, statement := range []string{
		`update message_deliveries set handoff = 'pending' where attempt = 1`,
		`update message_deliveries set handoff = 'recorded', handed_over_at = now() where attempt = 1`,
		`update message_deliveries set write_receipt = 'taken', taken = '{"reason":"row_unsaved"}' where attempt = 1`,
		`update message_deliveries set taken = '{"reason":"turn_incomplete","tool_record":"named","tools":["Bash"]}' where attempt = 1`,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s after the migration: %v", statement, err)
		}
	}
	refused(`update message_deliveries set handoff = 'guessed' where attempt = 2`, "message_delivery_handoff_valid")
	refused(`update message_deliveries set handoff = 'recorded' where attempt = 2`, "message_delivery_handoff_recorded")
	refused(`update message_deliveries set handed_over_at = now() where attempt = 2`, "message_delivery_handoff_recorded")
	refused(`update message_deliveries set taken = '{"reason":"row_unsaved"}' where attempt = 2`, "message_delivery_taken_valid")
	refused(`update message_deliveries set write_receipt = 'taken', taken = '{"reason":"guessed"}' where attempt = 2`, "message_delivery_taken_valid")
	refused(`update message_deliveries set write_receipt = 'saved' where attempt = 2`, "message_write_receipt_valid")
}

// The rollback refuses while an attempt holds a taken receipt, keeping the columns and the
// record; once none does it drops the columns, narrows the receipt check back and deletes its
// record, and the next boot applies the migration again.
func TestDeliveryHandoffRollbackWaitsForTakenReceiptsAndIsAppliedAgainAfter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, deliveryHandoffVersion)
	if _, err := store.Pool.Exec(ctx, `
		insert into messages (id, author, body, target) values
			('00000000-0000-4000-8000-000000000082', '{"kind":"user","id":"alice"}', 'A taken Send', 'session:taken');
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, write_receipt, taken, handoff, handed_over_at) values
			('00000000-0000-4000-8000-000000000082', 1, 'steer', 'taken', 'sent', 'taken', '{"reason":"row_unsaved"}', 'recorded', now());
	`); err != nil {
		t.Fatalf("seed a taken receipt: %v", err)
	}
	down := rollback(t, "20261217003000_delivery_handoff")
	_, err := store.Pool.Exec(ctx, down)
	var failure *pgconn.PgError
	if !errors.As(err, &failure) || failure.Code != "23514" || failure.ConstraintName != "message_write_receipt_valid" {
		t.Fatalf("rollback beside a taken receipt: %v, want SQLSTATE 23514 naming message_write_receipt_valid", err)
	}
	if !migrationRecorded(t, store, deliveryHandoffVersion) {
		t.Fatal("refused rollback lost its migration record")
	}
	var taken int
	if err := store.Pool.QueryRow(ctx, `select count(*) from message_deliveries where taken is not null`).Scan(&taken); err != nil || taken != 1 {
		t.Fatalf("refused rollback kept %d take reports, %v; want 1", taken, err)
	}
	if _, err := store.Pool.Exec(ctx, `update message_deliveries set write_receipt = 'written', written_at = now(), taken = null`); err != nil {
		t.Fatalf("replace the taken receipt: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, down); err != nil {
		t.Fatalf("roll back once no taken receipt stands: %v", err)
	}
	if migrationRecorded(t, store, deliveryHandoffVersion) {
		t.Fatal("rollback kept its migration record")
	}
	var columns int
	if err := store.Pool.QueryRow(ctx, `select count(*) from information_schema.columns
		where table_name = 'message_deliveries' and column_name in ('handoff', 'handed_over_at', 'taken')
		and table_schema = current_schema()`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("rollback left %d of the three columns, %v", columns, err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, deliveryHandoffVersion)); err != nil {
		t.Fatalf("apply the migration again: %v", err)
	}
}
