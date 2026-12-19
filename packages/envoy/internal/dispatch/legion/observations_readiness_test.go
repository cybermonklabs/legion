package legion

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestPositionReadinessWaitsInSeparateBoundedTransactions: a readiness pass (awaitPosition) may
// wait first on the setting and then on the cursor. The two waits must not add up in one implicit
// transaction: every sample of the pass's backend shows no transaction older than
// storetest.HeldWaitTransactionBound, while the setting is held for most of one try and the cursor
// past storetest.HeldWaitSpan. The real write takes both rows again in its own order.
func TestPositionReadinessWaitsInSeparateBoundedTransactions(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound across sequential row waits.
	database, _, _ := readyHeldBatch(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setting := beginPositionHolder(t, database, `select 1 from legion_settings where project = 'INFRA' for update`)
	cursor := beginPositionHolder(t, database, `select 1 from legion_event_cursors where project = 'INFRA' for update`)
	pool, pid := oneConnectionPool(t, database)
	answered := make(chan error, 1)
	go func() { answered <- awaitPosition(ctx, pool, "INFRA", positionReadiness...) }()
	if err, early := storetest.WaitForQueuedBehind(t, setting.tx, pid, answered); early {
		t.Fatalf("readiness answered %v before waiting for the setting", err)
	}
	stop := storetest.SampleHeldWait(t, database, pid)
	firstPart := time.NewTimer(3 * store.SessionLockTry / 4)
	<-firstPart.C
	if err := setting.tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err, early := storetest.WaitForQueuedBehind(t, cursor.tx, pid, answered); early {
		t.Fatalf("readiness answered %v before waiting for the cursor", err)
	}
	secondPart := time.NewTimer(storetest.HeldWaitSpan)
	<-secondPart.C
	samples := stop()
	if err := cursor.tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the position readiness pass", answered); err != nil {
		t.Fatal(err)
	}
	t.Logf("sequential position locks: %d samples over %v; longest transaction %v", samples.Samples, samples.Span, samples.Longest)
	if samples.Samples == 0 || samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Fatalf("readiness kept a transaction for %v in %d samples, want below %v", samples.Longest, samples.Samples, storetest.HeldWaitTransactionBound)
	}
}

// TestPositionReadinessBoundsSequentialHoldersOfOneRow: one try of the cursor's readiness statement
// can wait first on the tuple lock of an earlier waiter and then on that waiter's transaction once
// it holds the row. lock_timeout bounds each of those waits apart and starts again at the second;
// the try's statement_timeout bounds the whole statement (store.RowTryBound). Here a first holder
// keeps the cursor for most of one try while a second queues behind it and the pass behind the
// second; then the second holds the row past storetest.HeldWaitSpan. Every sample of the pass's
// backend shows no transaction older than storetest.HeldWaitTransactionBound, and the pass ends
// once the second lets go.
func TestPositionReadinessBoundsSequentialHoldersOfOneRow(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound across two sequential holders.
	database, _, _ := readyHeldBatch(t)
	ctx := context.Background()
	const lock = `select 1 from legion_event_cursors where project = 'INFRA' for update`
	first := beginPositionHolder(t, database, lock)
	second := beginPositionHolder(t, database, "")
	secondReady := make(chan error, 1)
	go func() {
		_, err := second.tx.Exec(ctx, lock)
		secondReady <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, first.tx, second.pid, secondReady); early {
		t.Fatalf("the second holder answered %v before it queued behind the first", err)
	}
	pool, pid := oneConnectionPool(t, database)
	answered := make(chan error, 1)
	go func() { answered <- awaitPosition(ctx, pool, "INFRA", positionReadiness[1]) }()
	// Polled through the first holder's connection: the second's is busy with its own wait, and the
	// pass queued behind the second counts as queued behind the first.
	if err, early := storetest.WaitForQueuedBehind(t, first.tx, pid, answered); early {
		t.Fatalf("readiness answered %v before it queued behind the second holder", err)
	}
	stop := storetest.SampleHeldWait(t, database, pid)
	firstPart := time.NewTimer(3 * store.SessionLockTry / 4)
	<-firstPart.C
	if err := first.tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second holder to hold the cursor", secondReady); err != nil {
		t.Fatal(err)
	}
	secondPart := time.NewTimer(storetest.HeldWaitSpan)
	<-secondPart.C
	samples := stop()
	if err := second.tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the cursor readiness pass", answered); err != nil {
		t.Fatal(err)
	}
	t.Logf("sequential cursor holders: %d samples over %v; longest transaction %v", samples.Samples, samples.Span, samples.Longest)
	if samples.Samples == 0 || samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Fatalf("readiness kept a transaction for %v in %d samples, want below %v", samples.Longest, samples.Samples, storetest.HeldWaitTransactionBound)
	}
}

// TestPositionReadinessEndsAtItsCallersDeadline: a pass whose caller's deadline comes while the
// cursor is held answers that deadline's error, its last try bounded by what was left of it.
func TestPositionReadinessEndsAtItsCallersDeadline(t *testing.T) {
	t.Parallel()
	database, _, _ := readyHeldBatch(t)
	beginPositionHolder(t, database, `select 1 from legion_event_cursors where project = 'INFRA' for update`)
	pool, _ := oneConnectionPool(t, database)
	ctx, cancel := context.WithTimeout(context.Background(), store.SessionLockTry+store.SessionLockTry/2)
	defer cancel()
	started := time.Now()
	err := awaitPosition(ctx, pool, "INFRA", positionReadiness...)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("readiness past its caller's deadline answered %v, want %v", err, context.DeadlineExceeded)
	}
	if took := time.Since(started); took > 2*store.SessionLockTry {
		t.Fatalf("readiness ran %v past a deadline of %v", took, store.SessionLockTry+store.SessionLockTry/2)
	}
	// A try that the deadline cut gives its connection back as pgx closes it, just after it answers.
	testwait.Until(t, "the readiness pass's connection to be back in its pool", func() (int32, bool) {
		acquired := pool.Stat().AcquiredConns()
		return acquired, acquired == 0
	})
}

// TestPositionReadinessBoundsEachTryWhileItsStatementIsParsed: a readiness pass's try sets its
// bound before its statement is parsed (store.BeginTry). While a migration holds legion_settings in
// access exclusive mode past one try, the pass's statement, which its connection has never
// prepared, waits at its parse; each try ends at its bound, so no sample of the pass's backend
// shows a transaction older than storetest.HeldWaitTransactionBound, and the pass ends once the
// table is let go.
func TestPositionReadinessBoundsEachTryWhileItsStatementIsParsed(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound across a held table.
	database := storetest.Open(t)
	pool, pid := oneConnectionPool(t, database)
	samples, err := storetest.HoldTablePastATry(t, database, "legion_settings", pid, func() error {
		return awaitPosition(context.Background(), pool, "INFRA", positionReadiness[0])
	})
	if err != nil {
		t.Fatalf("the readiness pass answered %v once legion_settings was let go, want nil", err)
	}
	if samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Errorf("a readiness try kept its transaction open %v while legion_settings was held, want under %v: it waited at its statement's parse outside its bound", samples.Longest, storetest.HeldWaitTransactionBound)
	}
}
