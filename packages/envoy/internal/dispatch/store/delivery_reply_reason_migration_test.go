package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const deliveryReplyReasonVersion = 20261214202512

func TestDeliveryReplyReasonMigrationAddsTheColumnWithoutRewritingAnAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, deliveryReplyReasonVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into messages (id, author, body, target) values
			('00000000-0000-4000-8000-000000000061', '{"kind":"user","id":"alice"}', 'A Send', 'session:input');
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, held_reason, held_at) values
			('00000000-0000-4000-8000-000000000061', 1, 'steer', 'input', 'sent', null, 'undecided_input', now()),
			('00000000-0000-4000-8000-000000000061', 2, 'steer', 'input', 'failed', 'Claude Code cannot tell', null, null);
	`); err != nil {
		t.Fatalf("seed existing attempts: %v", err)
	}
	read := func() string {
		var state string
		if err := store.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(d) - 'reply_reason' order by attempt)::text
			from message_deliveries d`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := read()
	up, err := migrationFiles.ReadFile("migrations/20261214202512_delivery_reply_reason.up.sql")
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
	if err := store.migrate(ctx, migrationsThrough(t, deliveryReplyReasonVersion)); err != nil {
		t.Fatalf("migrate delivery reply reason: %v", err)
	}
	if after := read(); after != before {
		t.Fatalf("migration rewrote existing attempts: before=%s after=%s", before, after)
	}
	var unset int
	if err := store.Pool.QueryRow(ctx, `select count(*) from message_deliveries where reply_reason is null`).Scan(&unset); err != nil || unset != 2 {
		t.Fatalf("attempts without a reply reason = %d, %v; want both", unset, err)
	}
	if _, err := store.Pool.Exec(ctx, `update message_deliveries set reply_reason = 'transcript_unread' where attempt = 1`); err != nil {
		t.Fatalf("store transcript_unread after the migration: %v", err)
	}
	for _, reason := range []string{"superseded", "legacy_unknown", ""} {
		_, err := store.Pool.Exec(ctx, `update message_deliveries set reply_reason = $1 where attempt = 2`, reason)
		var failure *pgconn.PgError
		if !errors.As(err, &failure) || failure.Code != "23514" || failure.ConstraintName != "message_delivery_reply_reason_valid" {
			t.Fatalf("reply_reason %q: %v, want SQLSTATE 23514 naming message_delivery_reply_reason_valid", reason, err)
		}
	}
}
