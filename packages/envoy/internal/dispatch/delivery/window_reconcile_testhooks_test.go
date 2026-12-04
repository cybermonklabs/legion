//go:build testhooks

package delivery

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/testgate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// After a test reset empties the window facts and duty_passes, ResetForTest makes the running
// WindowReconcile loop run a full pass before WindowReconcileInterval ends rather than waiting up
// to five minutes. Negative control: no reset, and no full pass runs before the interval ends.
func TestWindowReconcileOwesAPassAfterResetForTest(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	start := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	r.loopClock = fake

	leases, err := r.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := leases.For(windowReconcileLease)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx, lease, nil)
	}()
	defer func() {
		cancel()
		<-done
	}()

	repoCount := func() int {
		var n int
		if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_repositories`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	testwait.Eventually(t, "the boot full pass to fill merge_window_repositories", func() bool {
		return repoCount() == 1
	})
	fake.AwaitArmedAt(t, "the next scheduled full pass", start.Add(WindowReconcileInterval))

	// Simulate the database reset emptying window facts and duty_passes.
	if _, err := r.pool.Exec(ctx, `delete from merge_window_repositories; delete from duty_passes`); err != nil {
		t.Fatalf("simulate reset: %v", err)
	}
	if repoCount() != 0 {
		t.Fatalf("merge_window_repositories count = %d after delete, want 0", repoCount())
	}

	// Move past MinGap (2s), well before WindowReconcileInterval (5m).
	fake.Advance(windowWakeGap)
	if err := r.ResetForTest(ctx); err != nil {
		t.Fatalf("ResetForTest: %v", err)
	}

	testwait.Eventually(t, "a full pass after ResetForTest before WindowReconcileInterval ends", func() bool {
		return repoCount() == 1
	})
	if elapsed := fake.Now().Sub(start); elapsed >= WindowReconcileInterval {
		t.Fatalf("elapsed fake time = %v, want < %v", elapsed, WindowReconcileInterval)
	}
}

// ResetForTest must never wait for WindowReconcile.Run while the test gate holds its loop at
// duty.Exclusive. With the gate closed and the loop blocked at it, ResetForTest returns at once;
// once the gate opens, a full pass runs before WindowReconcileInterval ends. Negative control: a
// send that waits for the loop, and ResetForTest does not return while the gate is closed.
func TestWindowReconcileResetWhileItsLoopWaitsAtTheGate(t *testing.T) {
	// Not parallel: it closes the process's one test gate (testgate.Close), at which leased passes
	// of other tests in this package would wait.
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	start := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	r.loopClock = fake

	leases, err := r.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := leases.For(windowReconcileLease)
	if err != nil {
		t.Fatal(err)
	}

	wake := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx, lease, wake)
	}()
	defer func() {
		cancel()
		<-done
	}()

	repoCount := func() int {
		var n int
		if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_repositories`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	testwait.Eventually(t, "the boot full pass to fill merge_window_repositories", func() bool {
		return repoCount() == 1
	})
	fake.AwaitArmedAt(t, "the next scheduled full pass", start.Add(WindowReconcileInterval))

	// Simulate the database reset emptying window facts and duty_passes.
	if _, err := r.pool.Exec(ctx, `delete from merge_window_repositories; delete from duty_passes`); err != nil {
		t.Fatalf("simulate reset: %v", err)
	}

	// Move past MinGap, close the gate, and wake the loop so its next turn blocks at the gate
	// inside duty.Exclusive (attempting a Refresh, since due is still minutes away).
	fake.Advance(windowWakeGap)
	if err := testgate.Close(testwait.Context(t)); err != nil {
		t.Fatalf("testgate.Close: %v", err)
	}
	var openOnce sync.Once
	open := func() { openOnce.Do(testgate.Open) }
	t.Cleanup(open)

	wake <- struct{}{}
	testwait.Until(t, "WindowReconcile's loop to wait at the closed test gate", func() ([]string, bool) {
		waiters := testgate.Waiters()
		return waiters, slices.Contains(waiters, windowReconcileLease)
	})

	// Call ResetForTest while the gate is closed and the loop is blocked at it: it must return at
	// once without waiting for the loop.
	resetDone := make(chan error, 1)
	go func() {
		resetDone <- r.ResetForTest(ctx)
	}()
	var resetErr error
	testwait.Eventually(t, "ResetForTest to return while the gate is closed", func() bool {
		select {
		case resetErr = <-resetDone:
			return true
		default:
			return false
		}
	})
	if resetErr != nil {
		t.Fatalf("ResetForTest: %v", resetErr)
	}

	// Open the gate: the blocked Refresh finishes, then the reset signal runs a full Pass at the
	// next turn once MinGap elapses (still well before WindowReconcileInterval).
	open()
	fake.AwaitArmedAt(t, "the post-reset full pass timer", start.Add(2*windowWakeGap))
	fake.Advance(windowWakeGap)

	testwait.Eventually(t, "a full pass after the gate opened", func() bool {
		return repoCount() == 1
	})
	if elapsed := fake.Now().Sub(start); elapsed >= WindowReconcileInterval {
		t.Fatalf("elapsed fake time = %v, want < %v", elapsed, WindowReconcileInterval)
	}
}
