//go:build testhooks

package docs

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// blockIndexCursorEventID reads this build's event_id from block_index_event_cursors.
func blockIndexCursorEventID(t *testing.T, database *store.Store, buildCommit string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(),
		`select event_id from block_index_event_cursors where build_commit = $1`, buildCommit).Scan(&id); err != nil {
		t.Fatalf("read block_index_event_cursors for %q: %v", buildCommit, err)
	}
	return id
}

// A block-index tick paused after reading safe across HoldBlockIndexReset / ReleaseBlockIndexReset(true)
// must roll back without committing its pre-reset cursor; a tick due while the fence is held must
// return without reading safe; after ReleaseBlockIndexReset(true) the horizon generation advances,
// objectPassFinished clears, and the next tick reads and commits again; after
// ReleaseBlockIndexReset(false) both the horizon generation and objectPassFinished stay unchanged.
// Negative control: removing the commit-time check lets the paused tick commit its old cursor.
func TestTheBlockIndexResetFenceHoldsOldTicksAcrossAReset(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, service := blockIndexService(t)

	// Advance pre-reset event log to id >= 3 and let the service prove its horizon and record a
	// cursor and objectPassFinished.
	for range 3 {
		appendUnrelatedIssueEvent(t, database, "CORE-1")
	}
	if _, err := service.blockIndexHorizon().Await(ctx); err != nil {
		t.Fatalf("await pre-reset safe horizon: %v", err)
	}
	reconcileBlockIndex(t, service, "")
	if got := blockIndexCursorEventID(t, database, service.buildCommit); got < 3 {
		t.Fatalf("pre-reset cursor event_id = %d, want >= 3", got)
	}
	if service.objectPassFinished.Load() == 0 {
		t.Fatal("pre-reset objectPassFinished = 0, want non-zero after first tick")
	}

	// Pause a tick after it reads safe >= 3 (before it opens its cursor tx).
	entered := make(chan int64, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseTick := func() { releaseOnce.Do(func() { close(release) }) }
	var safeReads atomic.Int32
	service.AfterBlockIndexSafeReadForTest(func(_ context.Context, safe int64) {
		if safeReads.Add(1) == 1 {
			entered <- safe
			<-release
		}
	})
	pausedDone := make(chan error, 1)
	pausedFinished := make(chan struct{})
	go func() {
		defer close(pausedFinished)
		_, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
		pausedDone <- err
	}()
	testcleanup.Add(t, func() {
		service.AfterBlockIndexSafeReadForTest(nil)
		releaseTick()
		<-pausedFinished
	})
	pausedSafe := testwait.Receive(t, "paused tick to read safe", entered)
	if pausedSafe < 3 {
		t.Fatalf("paused tick read safe = %d, want >= 3", pausedSafe)
	}

	// Hold the fence, simulate Phase 2 resetting events and block_index_event_cursors to 0, and
	// verify a tick due while the fence is held returns at once without reading safe.
	service.HoldBlockIndexReset()
	for _, stmt := range []string{
		`delete from events`,
		`delete from event_horizon`,
		`alter sequence events_id_seq restart with 1`,
		`update issues set last_seq = 0 where key = 'CORE-1'`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("simulate Phase 2 reset (%s): %v", stmt, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		update block_index_event_cursors
		set event_id = 0, another_build_seen = false, object_nodes_owed_at = null
		where build_commit = $1
	`, service.buildCommit); err != nil {
		t.Fatalf("simulate Phase 2 cursor reset: %v", err)
	}

	// A tick due while held returns without reading safe.
	if _, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{}); err != nil {
		t.Fatalf("tick while fence held: %v", err)
	}
	if got := safeReads.Load(); got != 1 {
		t.Fatalf("safe read count while fence held = %d, want 1 (the paused tick alone)", got)
	}
	// On a fresh service whose eventHorizon has not been initialized yet, a tick while held does
	// not even touch blockIndexHorizon().
	fresh := blockIndexProcess(t, database, "fresh-held")
	fresh.HoldBlockIndexReset()
	if _, err := fresh.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{}); err != nil {
		t.Fatalf("fresh service tick while fence held: %v", err)
	}
	if fresh.eventHorizon.Load() != nil {
		t.Fatal("fresh service initialized eventHorizon while fence was held, want early return before reading safe")
	}
	fresh.ReleaseBlockIndexReset(false)

	// Release the fence as committed (Phase 3): horizon generation advances and objectPassFinished
	// clears. Then let the paused pre-reset tick finish and verify it rolls back without writing
	// its pre-reset cursor.
	genBeforeCommit := service.blockIndexHorizon().Generation()
	service.ReleaseBlockIndexReset(true)
	if genAfterCommit := service.blockIndexHorizon().Generation(); genAfterCommit <= genBeforeCommit {
		t.Fatalf("horizon generation after ReleaseBlockIndexReset(true) = %d, want > %d", genAfterCommit, genBeforeCommit)
	}
	if got := service.objectPassFinished.Load(); got != 0 {
		t.Fatalf("objectPassFinished after ReleaseBlockIndexReset(true) = %d, want 0", got)
	}

	releaseTick()
	if err := testwait.Receive(t, "paused tick to finish after release", pausedDone); err != nil {
		t.Fatalf("paused tick returned error: %v", err)
	}
	if got := blockIndexCursorEventID(t, database, service.buildCommit); got != 0 {
		t.Fatalf("cursor event_id after paused pre-reset tick finished = %d, want 0 (fence must roll back pre-reset commit)", got)
	}

	// After release, the next tick reads and commits post-reset event 1.
	service.AfterBlockIndexSafeReadForTest(nil)
	if id := appendUnrelatedIssueEvent(t, database, "CORE-1"); id != 1 {
		t.Fatalf("post-reset event id = %d, want 1", id)
	}
	if _, err := service.blockIndexHorizon().Await(ctx); err != nil {
		t.Fatalf("await post-reset safe horizon: %v", err)
	}
	reconcileBlockIndex(t, service, "")
	if got := blockIndexCursorEventID(t, database, service.buildCommit); got != 1 {
		t.Fatalf("cursor event_id after post-reset tick = %d, want 1", got)
	}
	if service.objectPassFinished.Load() == 0 {
		t.Fatal("objectPassFinished after post-reset tick = 0, want non-zero")
	}

	// After a rollback (ReleaseBlockIndexReset(false)), horizon generation and objectPassFinished
	// stay unchanged.
	genBeforeRollback := service.blockIndexHorizon().Generation()
	finishedBeforeRollback := service.objectPassFinished.Load()
	service.HoldBlockIndexReset()
	service.ReleaseBlockIndexReset(false)
	if genAfterRollback := service.blockIndexHorizon().Generation(); genAfterRollback != genBeforeRollback {
		t.Fatalf("horizon generation after ReleaseBlockIndexReset(false) = %d, want unchanged %d", genAfterRollback, genBeforeRollback)
	}
	if finishedAfterRollback := service.objectPassFinished.Load(); finishedAfterRollback != finishedBeforeRollback {
		t.Fatalf("objectPassFinished after ReleaseBlockIndexReset(false) = %d, want unchanged %d", finishedAfterRollback, finishedBeforeRollback)
	}
}

// BlockIndexClockForTest lets a test make a RunBlockIndexReconciliation tick due on demand,
// including while HoldBlockIndexReset is active (the tick returns without reading safe) and after
// ReleaseBlockIndexReset(true) (subsequent ticks read and commit again).
func TestBlockIndexClockForTestDrivesTicksAcrossHoldAndRelease(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	start := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	service.BlockIndexClockForTest(fake)

	var safeReads atomic.Int32
	service.AfterBlockIndexSafeReadForTest(func(context.Context, int64) {
		safeReads.Add(1)
	})

	leases := excerptLeases(t, database)
	loopCtx, stopLoop := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		service.RunBlockIndexReconciliation(loopCtx, leases)
	}()
	testcleanup.Add(t, func() {
		stopLoop()
		<-loopDone
	})

	// Boot tick runs at start and arms the next tick one BlockIndexReconcileInterval later.
	fake.AwaitArmedAt(t, "the second block-index tick", start.Add(BlockIndexReconcileInterval))
	beforeHold := safeReads.Load()
	if beforeHold != 1 {
		t.Fatalf("safe reads after boot tick = %d, want 1", beforeHold)
	}

	// While the fence is held, making a tick due runs the loop turn without reading safe.
	service.HoldBlockIndexReset()
	fake.Advance(BlockIndexReconcileInterval)
	fake.AwaitArmedAt(t, "the third block-index tick after held turn", start.Add(2*BlockIndexReconcileInterval))
	if got := safeReads.Load(); got != beforeHold {
		t.Fatalf("safe reads during held tick = %d, want unchanged %d", got, beforeHold)
	}

	// After release, subsequent ticks read and commit post-reset event 1.
	service.ReleaseBlockIndexReset(true)
	if id := appendUnrelatedIssueEvent(t, database, "CORE-1"); id != 1 {
		t.Fatalf("event id = %d, want 1", id)
	}
	// Two ticks after Reset() prove safe == 1 on the fresh horizon and commit the cursor.
	fake.Advance(BlockIndexReconcileInterval)
	fake.AwaitArmedAt(t, "the fourth block-index tick", start.Add(3*BlockIndexReconcileInterval))
	fake.Advance(BlockIndexReconcileInterval)
	fake.AwaitArmedAt(t, "the fifth block-index tick", start.Add(4*BlockIndexReconcileInterval))
	if got := blockIndexCursorEventID(t, database, service.buildCommit); got != 1 {
		t.Fatalf("cursor event_id after release and two ticks = %d, want 1", got)
	}
}
