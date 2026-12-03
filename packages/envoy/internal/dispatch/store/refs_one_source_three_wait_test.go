package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestTheOneSourceSeedGivesWayBeforeAThirdWaitClosesACycle pins the write statement's own timeout
// rather than the per-wait lock_timeout. The seed batch inserts c1, then waits in turn on W1 (c2),
// W3 (c3) and W2 (c4), while W2 waits on the batch's c1 from the first wait on. W1 and W3 each hold
// their key for 350 ms from the batch's wait, measured by PostgreSQL, unless the batch returns
// first. Each hold is shorter than the 500 ms lock_timeout, but together they leave less than
// 500 ms of W2's 1 s deadlock_timeout when the batch starts its third wait. With lock_timeout
// alone PostgreSQL then cancels W2, a person's write, with 40P01. The 400 ms statement_timeout
// ends the batch before that cycle forms, so W2's update returns and commits.
func TestTheOneSourceSeedGivesWayBeforeAThirdWaitClosesACycle(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	seedBlockIndexIssue(t, store)

	const (
		c1 = "00000000-0000-0000-0000-000000000001"
		c2 = "00000000-0000-0000-0000-000000000002"
		c3 = "00000000-0000-0000-0000-000000000003"
		c4 = "00000000-0000-0000-0000-000000000004"
	)
	if _, err := store.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body)
		select id, 'CORE-1', '{"kind":"user","id":"alice"}', $1
		  from unnest(array[$2::uuid, $3::uuid, $4::uuid, $5::uuid]) as ids(id)
	`, "One key in `CORE-1` code.", c1, c2, c3, c4); err != nil {
		t.Fatalf("insert the four comments in the seed's key order: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `delete from refs_one_source_owed`); err != nil {
		t.Fatalf("clear what the comments' own triggers owed: %v", err)
	}
	restartTheOneSourceSeed(t, store)

	const edit = `update comments set body = body || ' Again.' where id = $1::uuid`
	beginWriter := func(name, id string) pgx.Tx {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", name, err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		if _, err := tx.Exec(ctx, edit, id); err != nil {
			t.Fatalf("%s owes comment %s through its trigger: %v", name, id, err)
		}
		return tx
	}
	w1, w3, w2 := beginWriter("W1", c2), beginWriter("W3", c3), beginWriter("W2", c4)
	w1PID, w3PID, w2PID := w1.Conn().PgConn().PID(), w3.Conn().PgConn().PID(), w2.Conn().PgConn().PID()

	observer, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a lock wait observer: %v", err)
	}
	defer observer.Release()
	type batchResult struct {
		done bool
		err  error
	}
	batch := make(chan batchResult, 1)
	w2Update := make(chan error, 1)
	waitForBlocker := func(what string, waiter, blocker uint32) uint32 {
		t.Helper()
		return testwait.Until(t, what, func() (uint32, bool) {
			var pid uint32
			if err := observer.QueryRow(ctx, `
				select coalesce((select pid from pg_stat_activity
				 where ($1::int = 0 or pid = $1) and `+lockwaittest.Waiting+`
				   and $2 = any(pg_blocking_pids(pid)) limit 1), 0)
			`, waiter, blocker).Scan(&pid); err != nil {
				t.Fatalf("read the lock wait for %s: %v", what, err)
			}
			return pid, pid != 0
		})
	}

	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		done, err := WalkRefsOneSourceSeed(callCtx, store.Pool, 4)
		batch <- batchResult{done, err}
	}()
	batchPID := waitForBlocker("the seed waiting on W1 for c2", 0, w1PID)

	go func() {
		defer close(w2Update)
		_, err := w2.Exec(callCtx, edit, c1)
		w2Update <- err
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "W2's update to return before cleanup", w2Update)
	}()
	waitForBlocker("W2 waiting on the seed for c1", w2PID, batchPID)

	const holdSeconds = 0.350
	var result batchResult
	var batchReturned bool
	waitForHold := func(what string, blocker uint32) {
		t.Helper()
		if batchReturned {
			return
		}
		testwait.Until(t, what, func() (float64, bool) {
			select {
			case result = <-batch:
				batchReturned = true
				return 0, true
			default:
			}
			var seconds float64
			if err := observer.QueryRow(ctx, `
				select coalesce(max(extract(epoch from clock_timestamp() - l.waitstart)), 0)::float8
				from pg_locks l
				where l.pid = $1 and not l.granted and l.waitstart is not null
				  and $2 = any(pg_blocking_pids(l.pid))
			`, batchPID, blocker).Scan(&seconds); err != nil {
				t.Fatalf("read the lock wait for %s: %v", what, err)
			}
			return seconds, seconds >= holdSeconds
		})
	}
	waitForHold("the seed waiting on W1 for 350 ms or returning", w1PID)
	if err := w1.Commit(ctx); err != nil {
		t.Fatalf("commit W1: %v", err)
	}
	waitForHold("the seed waiting on W3 for 350 ms or returning", w3PID)
	if err := w3.Commit(ctx); err != nil {
		t.Fatalf("commit W3: %v", err)
	}

	if !batchReturned {
		result = testwait.Receive(t, "the seed batch to return", batch)
	}
	if err := testwait.Receive(t, "W2 to update c1", w2Update); err != nil {
		t.Errorf("W2 update of c1: %v, want no error", err)
	}
	if err := w2.Commit(ctx); err != nil {
		t.Errorf("commit W2: %v, want no error", err)
	}
	if result.done || !IsRefsOneSourceSeedGiveWay(result.err) {
		t.Fatalf("seed batch returned done = %v, error = %v, want not done and a give-way timeout", result.done, result.err)
	}
	t.Logf("seed batch gave way: %v", result.err)

	walkTheOneSourceSeed(t, store, 4)
	assertOwedOneSource(t, store, owedSource{"comment", c1}, owedSource{"comment", c2}, owedSource{"comment", c3}, owedSource{"comment", c4})
}
