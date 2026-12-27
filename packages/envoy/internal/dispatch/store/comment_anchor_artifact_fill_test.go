package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const anchorFillFirst = "00000000-0000-4000-8000-000000000001"
const anchorFillLast = "ffffffff-ffff-4fff-bfff-ffffffffffff"

type anchorFillResult struct {
	rows int64
	err  error
}

func anchorFillStore(t *testing.T) *Store {
	t.Helper()
	db := openTestStore(t)
	if _, err := db.Pool.Exec(testwait.Context(t), `
		insert into projects (key, name, default_assignee) values ('FILL', 'Fill', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('FILL-1', 'FILL', 1, 'The fill', '{"kind":"user","id":"alice"}', 'a');
		insert into comments (id, issue_key, author, body, anchor) values
		('`+anchorFillFirst+`', 'FILL-1', '{"kind":"user","id":"alice"}', 'First.', '{"artifact_id":"00000000-0000-4000-8000-000000000002"}'),
		('`+anchorFillLast+`', 'FILL-1', '{"kind":"user","id":"alice"}', 'Last.', '{"artifact_id":"00000000-0000-4000-8000-000000000002"}');
		delete from comment_anchor_artifacts;
		delete from comment_anchor_artifacts_fill;
		insert into comment_anchor_artifacts_fill default values;
	`); err != nil {
		t.Fatalf("owe two ordered comments to the real release fill: %v", err)
	}
	return db
}

func anchorFillPause(fake *clocktest.Fake, move bool) bool {
	var armed bool
	fake.SetWhen(func(now time.Time, deadlines []time.Time) (time.Time, bool) {
		due := now.Add(10 * time.Millisecond)
		armed = slices.ContainsFunc(deadlines, due.Equal)
		return due, armed && move
	})
	return armed
}

func requireAnchorBatchUnchanged(t *testing.T, db *Store) {
	t.Helper()
	var cursor *string
	var rows, cursors int
	if err := db.Pool.QueryRow(testwait.Context(t), `select id::text,
		(select count(*) from comment_anchor_artifacts), (select count(*) from comment_anchor_artifacts_fill)
		from comment_anchor_artifacts_fill`).Scan(&cursor, &rows, &cursors); err != nil {
		t.Fatalf("read the refused batch's projection and cursor: %v", err)
	}
	if cursor != nil || rows != 0 || cursors != 1 {
		t.Fatalf("refused batch left cursor %v, %d facts and %d cursor rows, want NULL, 0 and 1", cursor, rows, cursors)
	}
	probe, err := db.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	if _, err := probe.Exec(testwait.Context(t), `select 1 from comments where id = $1 for update nowait`, anchorFillFirst); err != nil {
		t.Fatalf("refused batch retained an earlier source-row lock: %v", err)
	}
}

func startHeldAnchorFill(t *testing.T, db *Store, makeContext func(*clocktest.Fake) (context.Context, context.CancelFunc)) (*clocktest.Fake, pgx.Tx, uint32, context.CancelFunc, <-chan anchorFillResult) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select 1 from comments where id = $1 for update`, anchorFillLast); err != nil {
		t.Fatalf("hold the last source row across fill retries: %v", err)
	}
	filling, pid := singleConnection(t, db)
	fake := FakeClockForTest(filling)
	fillCtx, cancel := makeContext(fake)
	done := make(chan anchorFillResult, 1)
	var workers sync.WaitGroup
	workers.Go(func() {
		rows, err := filling.FillCommentAnchorArtifacts(fillCtx)
		done <- anchorFillResult{rows, err}
	})
	t.Cleanup(func() { cancel(); workers.Wait() })
	awaitAnchorFillPause(t, holder, pid, fake, done)
	return fake, holder, pid, cancel, done
}

func awaitAnchorFillPause(t *testing.T, holder pgx.Tx, pid uint32, fake *clocktest.Fake, done <-chan anchorFillResult) {
	t.Helper()
	testwait.Until(t, "the real anchor fill to roll back its refused batch and arm its retry pause", func() (bool, bool) {
		select {
		case result := <-done:
			t.Fatalf("the fill returned while a source row is held: (%d, %v)", result.rows, result.err)
		default:
		}
		var queued bool
		if err := holder.QueryRow(testwait.Context(t), `select pg_backend_pid() = any(pg_blocking_pids($1))`, int32(pid)).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if queued {
			t.Fatal("the release fill queued behind a source-row lock instead of refusing its whole batch")
		}
		paused := anchorFillPause(fake, false)
		return paused, paused
	})
}

func TestTheReleaseAnchorFillRetriesAWholeRefusedBatchAfterTheSourceCommits(t *testing.T) {
	t.Parallel()
	db := anchorFillStore(t)
	fake, holder, pid, _, done := startHeldAnchorFill(t, db, func(*clocktest.Fake) (context.Context, context.CancelFunc) {
		return context.WithCancel(testwait.Context(t))
	})
	requireAnchorBatchUnchanged(t, db)
	if !anchorFillPause(fake, true) {
		t.Fatal("the first retry pause disappeared")
	}
	awaitAnchorFillPause(t, holder, pid, fake, done)
	requireAnchorBatchUnchanged(t, db)
	if err := holder.Commit(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if !anchorFillPause(fake, true) {
		t.Fatal("the second retry pause disappeared")
	}
	result := testwait.Receive(t, "the real release fill after its source lock is released", done)
	if result.err != nil || result.rows != 2 {
		t.Fatalf("release fill = (%d, %v), want (2, nil)", result.rows, result.err)
	}
	var facts, cursors int
	if err := db.Pool.QueryRow(testwait.Context(t), `select (select count(*) from comment_anchor_artifacts),
		(select count(*) from comment_anchor_artifacts_fill)`).Scan(&facts, &cursors); err != nil {
		t.Fatal(err)
	}
	if facts != 2 || cursors != 0 {
		t.Fatalf("completed retry left %d facts and %d cursor rows, want 2 and 0", facts, cursors)
	}
	if rows, err := db.FillCommentAnchorArtifacts(testwait.Context(t)); rows != 0 || err != nil {
		t.Fatalf("idempotent release fill = (%d, %v), want (0, nil)", rows, err)
	}
}

func TestTheReleaseAnchorFillStopsWhileASourceLockRemainsHeld(t *testing.T) {
	t.Parallel()
	for _, deadline := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "deadline"}[deadline], func(t *testing.T) {
			t.Parallel()
			db := anchorFillStore(t)
			fake, _, _, cancel, done := startHeldAnchorFill(t, db, func(fake *clocktest.Fake) (context.Context, context.CancelFunc) {
				if deadline {
					return fake.WithTimeout(testwait.Context(t), time.Minute)
				}
				return context.WithCancel(testwait.Context(t))
			})
			requireAnchorBatchUnchanged(t, db)
			want := context.Canceled
			if deadline {
				want = context.DeadlineExceeded
				fake.Advance(time.Minute)
			} else {
				cancel()
			}
			result := testwait.Receive(t, "the release fill to stop without the held source row being released", done)
			if result.rows != 0 || !errors.Is(result.err, want) {
				t.Fatalf("interrupted fill = (%d, %v), want (0, %v)", result.rows, result.err, want)
			}
			requireAnchorBatchUnchanged(t, db)
		})
	}
}

func TestTheReleaseAnchorFillReturnsAnUnrelatedSQLErrorWithoutRetrying(t *testing.T) {
	t.Parallel()
	db := anchorFillStore(t)
	fake := FakeClockForTest(db)
	if _, err := db.Pool.Exec(testwait.Context(t), `create function refuse_anchor_fill_for_test() returns trigger language plpgsql as $$
		begin raise exception 'the unrelated fill failure' using errcode = '22012'; end $$;
		create trigger refuse_anchor_fill_for_test before insert on comment_anchor_artifacts
		for each row execute function refuse_anchor_fill_for_test()`); err != nil {
		t.Fatal(err)
	}
	rows, err := db.FillCommentAnchorArtifacts(testwait.Context(t))
	if rows != 0 || !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
		t.Fatalf("unrelated SQL failure = (%d, %v), want (0, SQLSTATE %s)", rows, err, pgerrcode.DivisionByZero)
	}
	if anchorFillPause(fake, false) {
		t.Fatal("the unrelated SQL failure armed a lock retry")
	}
	requireAnchorBatchUnchanged(t, db)
}

func TestTheReleaseAnchorFillUsesTheCursorIndexAcrossGenericPlanBatches(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openTestStore(t)
	const (
		total      = 20000
		lateOffset = 18000
		staleIndex = 18010
		batchSize  = 50
		readBound  = 1000
	)
	uuidOf := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	lateID, staleID := uuidOf(lateOffset), uuidOf(staleIndex)
	if _, err := db.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FILLP', 'Fill Plan', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('FILLP-1', 'FILLP', 1, 'The fill plan', '{"kind":"user","id":"alice"}', 'a');
	`); err != nil {
		t.Fatalf("seed project and issue for anchor fill plan test: %v", err)
	}
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table public.comments disable trigger user`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into public.comments (id, issue_key, author, body, anchor)
			select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
			       'FILLP-1', '{"kind":"user","id":"alice"}', 'Anchored.',
			       case when n = $2 then null else '{"artifact_id":"00000000-0000-4000-8000-000000000002"}'::jsonb end
			from generate_series(1, $1) as n
		`, total, staleIndex); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into public.comment_anchor_artifacts (comment_id, issue_key, artifact_id, created_at)
			select id, issue_key, '00000000-0000-4000-8000-000000000002', created_at
			from public.comments
			where issue_key = 'FILLP-1'
		`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `alter table public.comments enable trigger user`)
		return err
	}); err != nil {
		t.Fatalf("seed %d anchored comments with one stale kept row: %v", total, err)
	}
	if _, err := db.Pool.Exec(ctx, `analyze public.comments; analyze public.comment_anchor_artifacts;`); err != nil {
		t.Fatalf("analyze comments and comment_anchor_artifacts: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		insert into public.comment_anchor_artifacts_fill (singleton, id)
		values (true, $1::uuid)
		on conflict (singleton) do update set id = excluded.id
	`, lateID); err != nil {
		t.Fatalf("position the anchor fill cursor at offset %d: %v", lateOffset, err)
	}
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire one connection for repeated fill batches: %v", err)
	}
	defer conn.Release()
	readCounts := func(q pgx.Tx) [2]int64 {
		t.Helper()
		var counts [2]int64
		if err := q.QueryRow(ctx, `
			select coalesce(sum(pg_stat_get_xact_tuples_returned(counted.relation)) filter (where counted.source = 'public.comments'::regclass), 0)::bigint,
			       coalesce(sum(pg_stat_get_xact_tuples_returned(counted.relation)) filter (where counted.source = 'public.comment_anchor_artifacts'::regclass), 0)::bigint
			from (select c.oid, c.oid from pg_class c
			      union all
			      select i.indrelid, i.indexrelid from pg_index i) as counted (source, relation)
			where counted.source in ('public.comments'::regclass, 'public.comment_anchor_artifacts'::regclass)`).Scan(&counts[0], &counts[1]); err != nil {
			t.Fatalf("read transaction tuple counters: %v", err)
		}
		return counts
	}
	for batch := 1; batch <= 8; batch++ {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin batch %d: %v", batch, err)
		}
		if batch == 8 {
			if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_generic_plan`); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("force generic plan on batch %d: %v", batch, err)
			}
		}
		before := readCounts(tx)
		var taken int
		if err := tx.QueryRow(ctx, `select public.comment_anchor_artifacts_fill_batch($1)`, batchSize).Scan(&taken); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("run anchor fill batch %d: %v", batch, err)
		}
		after := readCounts(tx)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit batch %d: %v", batch, err)
		}
		if taken != batchSize {
			t.Fatalf("batch %d took %d comments, want %d", batch, taken, batchSize)
		}
		commentsRead, anchorsRead := after[0]-before[0], after[1]-before[1]
		t.Logf("batch %d (generic=%t): comments=%d comment_anchor_artifacts=%d", batch, batch == 8, commentsRead, anchorsRead)
		if commentsRead > readBound || anchorsRead > readBound {
			t.Fatalf("batch %d read comments=%d comment_anchor_artifacts=%d (bound %d): cursor query did not seek past passed id",
				batch, commentsRead, anchorsRead, readBound)
		}
	}
	var stalePresent bool
	if err := db.Pool.QueryRow(ctx, `
		select exists (select 1 from public.comment_anchor_artifacts where comment_id = $1::uuid)
	`, staleID).Scan(&stalePresent); err != nil {
		t.Fatalf("check stale anchor row removal: %v", err)
	}
	if stalePresent {
		t.Fatalf("stale anchor row %s survived the late fill batch", staleID)
	}
}
