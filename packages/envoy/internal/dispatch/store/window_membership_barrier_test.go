package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWindowMembershipBarrierWaitsForAnEarlierBodyAndRecapturesAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, windowPreparationVersion))
	seedSwitchProject(t, database)
	switchExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SWIT', 'membership', 'Membership', 'doc', '{"kind":"user","id":"alice"}')`, switchWindowOwner)
	enqueueSwitchWindows(t, database.Pool, switchWindow{Suffix: "first", Text: "Same text.", Covers: []string{"first", "old"}})
	holder := beginSwitchTx(t, database)
	switchExec(t, holder, `select public.search_upkeep_touch_slots(array[public.search_upkeep_slot('document_block', $1)])`, switchWindowOwner)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	old, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	pid := int32(conn.PgConn().PID())
	called := make(chan error, 1)
	go func() {
		_, err := old.Exec(ctx, `select public.embedding_windows_enqueue('document_block', $1,
			'[{"suffix":"first","text":"Same text.","covers":["first","incoming"]}]'::jsonb)`, switchWindowOwner)
		called <- err
	}()
	waitForPIDQueuedBehind(t, holder, pid)
	if err := database.MigrateThrough(ctx, 20261230112200); err != nil {
		t.Fatal(err)
	}
	var barrier WindowMembershipBarrier
	if drained, err := DrainWindowMembershipWriters(ctx, database.Pool, &barrier); err != nil || drained {
		t.Fatalf("earlier function waiting in its body: drained %t, %v", drained, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the earlier function body to return", called); err != nil {
		t.Fatal(err)
	}
	barrier = WindowMembershipBarrier{}
	if drained, err := DrainWindowMembershipWriters(ctx, database.Pool, &barrier); err != nil || drained {
		t.Fatalf("restart before earlier writer commits: drained %t, %v", drained, err)
	}
	requireSwitchText(t, database.Pool, "uncommitted barrier", "false",
		`select (writers_drained_at is not null or completed_at is not null or seed_kind <> 0 or after_id is not null)::text
		from embedding_window_membership_repair where id`)
	if err := old.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireSwitchText(t, database.Pool, "the old body's inherited stale covers", "first,old",
		`select array_to_string(covers, ',') from embeddings where kind = 'document_block' and id = $1 || '#first'`, switchWindowOwner)
	if drained, err := DrainWindowMembershipWriters(ctx, database.Pool, &barrier); err != nil || !drained {
		t.Fatalf("committed earlier writer: drained %t, %v", drained, err)
	}
	barrier = WindowMembershipBarrier{}
	if drained, err := DrainWindowMembershipWriters(ctx, database.Pool, &barrier); err != nil || !drained {
		t.Fatalf("committed drain after restart: %t, %v", drained, err)
	}
}

func TestWindowMembershipCompletionRejectsUnfinishedPhasesAndOwnerDebt(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261230112200)
	for _, sql := range []string{
		`update embedding_window_membership_repair set completed_at = now() where id`,
		`update embedding_window_membership_repair set seed_kind = 1 where id`,
	} {
		if _, err := database.Pool.Exec(t.Context(), sql); !ReadSQLState(err).Is("23514") {
			t.Fatalf("invalid progress returned %v, want check violation", err)
		}
	}
	switchExec(t, database.Pool, `update embedding_window_membership_repair set writers_drained_at = now(), seed_kind = 4 where id`)
	switchExec(t, database.Pool, `insert into embedding_window_membership_owed (kind, id) values ('comment', gen_random_uuid())`)
	if _, err := database.Pool.Exec(t.Context(), `update embedding_window_membership_repair set completed_at = now() where id`); !ReadSQLState(err).Is("23514") {
		t.Fatalf("completion with owner debt returned %v, want check violation", err)
	}
	switchExec(t, database.Pool, `update embedding_window_membership_owed set reason = 'it cannot be repaired'`)
	switchExec(t, database.Pool, `update embedding_window_membership_repair set completed_at = now() where id`)
	if _, err := database.Pool.Exec(t.Context(), `insert into embedding_window_membership_owed (kind, id) values ('ask', gen_random_uuid())`); !ReadSQLState(err).Is("23514") {
		t.Fatalf("debt after completion returned %v, want check violation", err)
	}
}
