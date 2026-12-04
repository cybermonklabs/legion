//go:build testhooks

package duty_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testgate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every leased pass runs through Exclusive, and the test reset hook resets nothing while one runs:
// it closes the test gate, which waits until no pass is inside it. So a pass enters the gate before
// it takes its lease, and a loop's tick that comes while the gate is closed, its first one
// included, takes no lease until the gate opens. Close waits for a pass already running and names
// its lease when its bound comes first. A pass that takes a second lease inside it goes into the
// gate at once on the context its own entry marked, or it would wait at the gate for its own entry
// to end, and Close would wait for that entry until its bound.
func TestTheGateHoldsAFirstLeaseAndANestedOne(t *testing.T) {
	// Not parallel: it closes the process's one test gate (testgate.Close), at which the leased
	// passes of the tests beside it would wait.
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := testwait.Context(t)

	t.Run("a loop's first tick after Close takes no lease until Open", func(t *testing.T) {
		const name = "gate-first-tick"
		if err := testgate.Close(ctx); err != nil {
			t.Fatalf("Close with no pass running: %v", err)
		}
		open := openOnce(t)
		inside, finish := make(chan struct{}), make(chan struct{})
		startGatedLoop(t, ctx, leases, name, func(context.Context) {
			close(inside)
			<-finish
		}, finish)
		where := testwait.Until(t, "the loop's first tick to reach the closed gate, or to take its lease", func() (string, bool) {
			if slices.Contains(testgate.Waiters(), name) {
				return "held at the gate", true
			}
			if leaseHeld(ctx, t, database, name) {
				return "holding its lease", true
			}
			return "not yet at the gate", false
		})
		if where != "held at the gate" || leaseHeld(ctx, t, database, name) {
			t.Fatalf("the loop's first tick after Close is %s: the lease %q is held while the gate is closed", where, name)
		}
		open()
		testwait.Receive(t, "the loop's pass to run once the gate opened", inside)
		if !leaseHeld(ctx, t, database, name) {
			t.Errorf("the loop's pass runs after Open without its lease %q", name)
		}
	})

	t.Run("Close waits for a running pass and at its bound names its lease", func(t *testing.T) {
		const name = "gate-running-pass"
		held := startHeldPass(t, ctx, leases, name, func(context.Context) {})
		testwait.Receive(t, "the pass to run", held.inside)
		bound, reachBound := context.WithCancel(ctx)
		defer reachBound()
		closed := closeGateInBackground(bound)
		closeWaitsFor(t, closed, name)
		reachBound()
		err := testwait.Receive(t, "Close to return at its bound", closed)
		if err == nil || !strings.Contains(err.Error(), strconv.Quote(name)) {
			t.Fatalf("Close at its bound while the pass ran = %v, want an error naming the lease %q", err, name)
		}
		testwait.Returns(t, "a pass of another lease once Close reached its bound", func() {
			if !duty.Exclusive(ctx, nil, leases, "gate-after-the-bound", time.Time{}, 0, func(context.Context) {}) {
				t.Error("a pass of another lease did not run once Close reached its bound")
			}
		})
		held.release()
		if !held.result(t) {
			t.Errorf("the held pass did not run under its lease %q", name)
		}
	})

	t.Run("a pass that takes a lease inside it ends while Close waits for it", func(t *testing.T) {
		const outer, nested = "gate-outer-lease", "gate-nested-lease"
		var nestedRan bool
		held := startHeldPass(t, ctx, leases, outer, func(passCtx context.Context) {
			nestedRan = duty.Exclusive(passCtx, nil, leases, nested, time.Time{}, 0, func(context.Context) {})
		})
		testwait.Receive(t, "the outer pass to run", held.inside)
		bound, reachBound := context.WithCancel(ctx)
		defer reachBound()
		closed := closeGateInBackground(bound)
		closeWaitsFor(t, closed, outer)
		held.release()
		var closeErr error
		where := testwait.Until(t, "Close to return, or the nested lease's Enter to be held at the gate", func() (string, bool) {
			select {
			case closeErr = <-closed:
				return "Close returned", true
			default:
			}
			if slices.Contains(testgate.Waiters(), nested) {
				return "the nested Enter held at the gate", true
			}
			return "Close waiting", false
		})
		if where != "Close returned" {
			reachBound()
			err := testwait.Receive(t, "Close to return at its bound", closed)
			held.result(t)
			t.Fatalf("the pass's nested Exclusive waited at the gate for the pass's own entry, and Close reached its bound: %v", err)
		}
		if closeErr != nil {
			t.Fatalf("Close while the outer pass took its nested lease: %v", closeErr)
		}
		testgate.Open()
		if !held.result(t) {
			t.Errorf("the outer pass did not run under its lease %q", outer)
		}
		if !nestedRan {
			t.Errorf("the nested pass did not run under its lease %q", nested)
		}
	})
}

// heldPass is one Exclusive call a row holds inside its pass: inside closes once the pass runs,
// and the pass waits there until release, then runs the row's own step on the pass's context.
type heldPass struct {
	inside   chan struct{}
	release  func()
	returned chan struct{}
	ran      bool
}

// startHeldPass calls Exclusive for name, with no period, on a goroutine of its own, its pass held
// until release and then running then. Its cleanup releases the pass if the row has not, and waits
// for Exclusive to return.
func startHeldPass(t *testing.T, ctx context.Context, leases duty.Leases, name string, then func(context.Context)) *heldPass {
	t.Helper()
	held := &heldPass{inside: make(chan struct{}), returned: make(chan struct{})}
	proceed := make(chan struct{})
	var once sync.Once
	held.release = func() { once.Do(func() { close(proceed) }) }
	go func() {
		defer close(held.returned)
		held.ran = duty.Exclusive(ctx, nil, leases, name, time.Time{}, 0, func(passCtx context.Context) {
			close(held.inside)
			<-proceed
			then(passCtx)
		})
	}()
	t.Cleanup(func() {
		held.release()
		testwait.Receive(t, "the held pass of "+name+" to return", held.returned)
	})
	return held
}

// result waits for the held Exclusive call to return and answers whether it ran its pass.
func (h *heldPass) result(t *testing.T) bool {
	t.Helper()
	testwait.Receive(t, "the held Exclusive call to return", h.returned)
	return h.ran
}

// startGatedLoop runs a RunLeased loop for name, its first tick at start and the next an hour
// later, until the test ends; its cleanup closes finish, which the pass waits on, if the row has
// not, and waits for the loop to return.
func startGatedLoop(t *testing.T, ctx context.Context, leases duty.Leases, name string, pass func(context.Context), finish chan struct{}) {
	t.Helper()
	loopCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty.RunLeased(loopCtx, leases, name, time.Hour, duty.TickAtStart, pass)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case <-finish:
		default:
			close(finish)
		}
		testwait.Receive(t, "the leased loop to return after cancellation", done)
	})
}

// openOnce answers the Open that undoes the row's Close, which the row calls when it opens the gate
// and its cleanup calls if the row ended first, so a row that fails leaves the gate open.
func openOnce(t *testing.T) func() {
	var once sync.Once
	open := func() { once.Do(testgate.Open) }
	t.Cleanup(open)
	return open
}

// closeGateInBackground runs testgate.Close(ctx) on a goroutine of its own and answers what it
// returns.
func closeGateInBackground(ctx context.Context) <-chan error {
	closed := make(chan error, 1)
	go func() { closed <- testgate.Close(ctx) }()
	return closed
}

// closeWaitsFor waits until the running Close waits for exactly the entry of lease name, and fails
// t if Close returns first.
func closeWaitsFor(t *testing.T, closed <-chan error, name string) {
	t.Helper()
	var returned error
	where := testwait.Until(t, "Close to wait for the pass of "+name, func() ([]string, bool) {
		select {
		case returned = <-closed:
			return []string{"Close returned"}, true
		default:
		}
		got := testgate.WaitingOn()
		return got, slices.Equal(got, []string{name})
	})
	if slices.Equal(where, []string{"Close returned"}) {
		testgate.Open()
		t.Fatalf("Close returned %v while the pass of %q ran, before it waited for it", returned, name)
	}
}

// leaseHeld is duty.LeaseHeld of name on the test's database, failing t on an error.
func leaseHeld(ctx context.Context, t *testing.T, database *store.Store, name string) bool {
	t.Helper()
	held, err := duty.LeaseHeld(ctx, database.Pool, name)
	if err != nil {
		t.Fatalf("read whether the lease %q is held: %v", name, err)
	}
	return held
}
