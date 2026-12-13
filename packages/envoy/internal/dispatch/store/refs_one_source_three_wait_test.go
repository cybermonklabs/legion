package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestTheOneSourceSeedGivesWayBeforeAThirdWaitClosesACycle checks the timeout on the whole
// statement. The seed inserts c1, then waits on W1 (c2), W3 (c3) and W2 (c4). W2 waits on
// the seed for c1. PostgreSQL's clock sets the holds: W1 commits after the seed waits 350 ms
// and W3 commits after W2 waits 520 ms. Both commit sooner if the seed or W2 returns.
//
// Let g be the gap between the start of the seed's wait on W1 and the start of W2's wait.
// Without the statement timeout, the wait on W3 lasts about g + 170 ms. When g is under
// 330 ms, this fits within the 500 ms lock timeout and the seed reaches W2. W2's 1 s
// deadlock check comes about 20 ms before the seed's lock timeout and cancels W2 with 40P01.
// With the 400 ms statement timeout, the seed gives way regardless of g, and W2 commits.
// The test checks those results even if a wait ends before the observer sees it.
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
	w1PID, w2PID := InnerConnForTest(w1).PgConn().PID(), InnerConnForTest(w2).PgConn().PID()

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
	var result batchResult
	var w2Err error
	var batchReturned, w2Returned bool
	waitFor := func(what string, ready func() bool) {
		t.Helper()
		if batchReturned || w2Returned {
			return
		}
		testwait.Eventually(t, what, func() bool {
			select {
			case result = <-batch:
				batchReturned = true
				return true
			case w2Err = <-w2Update:
				w2Returned = true
				return true
			default:
				return ready()
			}
		})
	}

	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		done, err := WalkRefsOneSourceSeed(callCtx, store.Pool, 4)
		batch <- batchResult{done, err}
	}()
	var batchPID uint32
	waitFor("the seed waiting on W1 for c2 or returning", func() bool {
		if err := observer.QueryRow(ctx, `
			select coalesce((select pid from pg_stat_activity
			 where `+lockwaittest.Waiting+`
			   and $1 = any(pg_blocking_pids(pid)) limit 1), 0)
		`, w1PID).Scan(&batchPID); err != nil {
			t.Fatalf("read the seed's lock wait on W1: %v", err)
		}
		return batchPID != 0
	})
	if batchPID == 0 {
		t.Log("seed batch returned before its wait on W1 was observed")
	}

	go func() {
		_, err := w2.Exec(callCtx, edit, c1)
		w2Update <- err
	}()
	defer func() {
		cancel()
		if !w2Returned {
			_ = testwait.Receive(t, "W2's update to return before cleanup", w2Update)
		}
	}()
	if batchPID != 0 {
		waitFor("W2 waiting on the seed for c1 or either returning", func() bool {
			var gapSeconds float64
			err := observer.QueryRow(ctx, `
				select extract(epoch from w2.waitstart - seed.waitstart)::float8
				from pg_locks w2, pg_locks seed
				where w2.pid = $1 and not w2.granted and w2.waitstart is not null
				  and seed.pid = $2 and not seed.granted and seed.waitstart is not null
				  and $2 = any(pg_blocking_pids(w2.pid))
				  and $3 = any(pg_blocking_pids(seed.pid))
			`, w2PID, batchPID, w1PID).Scan(&gapSeconds)
			if err == pgx.ErrNoRows {
				return false
			}
			if err != nil {
				t.Fatalf("read W2's lock wait on the seed and the seed's lock wait on W1: %v", err)
			}
			t.Logf("g = %.3f ms (W2 wait start minus seed wait start on W1)", gapSeconds*1000)
			return true
		})
	}

	waitForHold := func(what string, waiter, blocker uint32, holdSeconds float64) {
		t.Helper()
		waitFor(what, func() bool {
			var seconds float64
			if err := observer.QueryRow(ctx, `
				select coalesce(max(extract(epoch from clock_timestamp() - l.waitstart)), 0)::float8
				from pg_locks l
				where l.pid = $1 and not l.granted and l.waitstart is not null
				  and $2 = any(pg_blocking_pids(l.pid))
			`, waiter, blocker).Scan(&seconds); err != nil {
				t.Fatalf("read the lock wait for %s: %v", what, err)
			}
			return seconds >= holdSeconds
		})
	}
	if batchPID != 0 {
		waitForHold("the seed waiting on W1 for 350 ms or either returning", batchPID, w1PID, 0.350)
	}
	if err := w1.Commit(ctx); err != nil {
		t.Fatalf("commit W1: %v", err)
	}
	if batchPID != 0 {
		waitForHold("W2 waiting on the seed for 520 ms or either returning", w2PID, batchPID, 0.520)
	}
	if err := w3.Commit(ctx); err != nil {
		t.Fatalf("commit W3: %v", err)
	}

	if !w2Returned {
		w2Err = testwait.Receive(t, "W2 to update c1", w2Update)
		w2Returned = true
	}
	if w2Err != nil {
		t.Errorf("W2 update of c1: %v, want no error", w2Err)
	}
	if err := w2.Commit(ctx); err != nil {
		t.Errorf("commit W2: %v, want no error", err)
	}
	if !batchReturned {
		result = testwait.Receive(t, "the seed batch to return", batch)
	}
	if result.done || !IsRefsOneSourceSeedGiveWay(result.err) {
		t.Fatalf("seed batch returned done = %v, error = %v, want not done and a give-way timeout", result.done, result.err)
	}
	t.Logf("seed batch gave way: %v", result.err)

	walkTheOneSourceSeed(t, store, 4)
	assertOwedOneSource(t, store, owedSource{"comment", c1}, owedSource{"comment", c2}, owedSource{"comment", c3}, owedSource{"comment", c4})
}
