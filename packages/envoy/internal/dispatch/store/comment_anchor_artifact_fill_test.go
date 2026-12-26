package store

import (
	"context"
	"errors"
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
