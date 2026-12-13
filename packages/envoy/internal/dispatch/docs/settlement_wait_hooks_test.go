//go:build testhooks

package docs

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A room's append held while Shutdown drains the room: the drain waits for it
// (waitForDurableAppends) and settles the document once it lands. Its wait wakes when the append
// lands and on nothing else, and the drain's settlement starts on the wake the landing gives it.
// The drain's budget (ShutdownDrainBudget) runs on the service's clock, a fake that is held, so no
// timer armed on it fires by itself and what the drain arms on it is read instead: once the drain
// is parked in its wait (the room's appendWaiters), the fake holds nothing beyond what it held
// before Shutdown but the budget, so a wait that arms a poll on the service's clock fails, and
// once Shutdown has returned it holds nothing beyond that at all, so a wait that left a timer
// behind fails. Each wake of the drain's wait is counted (settlementWoke). Once the drain is
// parked the append stays held for half a second (testwait.Span, for the reason it gives) and the
// count must not move across it, so a wait that wakes on anything but the landing, on any clock,
// more often than once in half a second fails. The count is also read at the append's commit
// (afterAppendCommit) and at the settlement's start (beforeSettleStart), a start counted only once
// the commit was seen, and exactly one wake falls between the two: the landing's, on which the
// drain settles. Two faulty drains still pass, since catching either needs a verdict on elapsed
// wall-clock time, which this repository's tests do not hold: one whose wait polls on the wall
// clock more slowly than once in half a second, and one that pauses on the wall clock between the
// landing's wake and the settlement's start.
func TestShutdownsDrainWakesOnceWhenARoomsHeldAppendLands(t *testing.T) {
	t.Parallel()
	const held = 500 * time.Millisecond
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	persist := NewPgVersioned(database)
	var counting atomic.Bool
	var committed, started atomic.Bool
	var wakes, wakesAtCommit, wakesAtStart atomic.Int64
	persist.afterAppendCommit = func(room string, _ persistence.Version) {
		if room == artifactID && counting.Load() && committed.CompareAndSwap(false, true) {
			wakesAtCommit.Store(wakes.Load())
		}
	}
	appends := &heldStore{VersionedStore: persist, room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
	serviceClock := clocktest.Held()
	service := newShutdownTestServiceOn(t, database, appends, serviceClock, nil)
	// Registered after the service, so it runs before its shutdown: a row that fails while the
	// room's append is held lets it go rather than leave that shutdown waiting on it.
	testcleanup.Add(t, appends.let)
	service.settlementWoke = func(room string) {
		if room == artifactID && counting.Load() {
			wakes.Add(1)
		}
	}
	service.settleSeams.beforeSettleStart = func(room string) {
		if room == artifactID && counting.Load() && committed.Load() && started.CompareAndSwap(false, true) {
			wakesAtStart.Store(wakes.Load())
		}
	}
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	waitForLandedAppends(t, service, artifactID)
	versioned, _, _ := latestDocumentVersion(t, database, artifactID)
	observer := storetest.SecondProcess(t, database)

	counting.Store(true)
	appends.armed.Store(true)
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	testwait.Receive(t, "the room's append to reach the store", appends.entered)
	before := serviceClock.Armed()
	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(testwait.Context(t)) }()
	testwait.Until(t, "the drain parked in its wait for the room's held append", func() (int, bool) {
		select {
		case err := <-shutdown:
			t.Fatalf("Shutdown returned (%v) before its drain parked in a wait for the room's held append", err)
		default:
		}
		waiters := appendWaiters(service, artifactID)
		return waiters, waiters == 1
	})
	parked := wakes.Load()
	if extra := armedBeyond(before, serviceClock.Armed()); len(extra) != 1 {
		t.Errorf("with the drain parked in its wait the service's clock holds %v beyond what it held before Shutdown, want the drain's budget alone: a wait that polls arms a timer for each poll", extra)
	}
	testwait.Span(t, held, "a poll in the drain's wait would run on a timer of no clock the test hands the service, "+
		"so the service's fake does not see it, and nothing in the test's state records a wake that a correct wait never makes; "+
		"synctest.Wait does not reach a service that waits on Postgres, and no later action's effect shows wakes that did not come, "+
		"so the append is held for half a second and the drain's wakes are counted across it")
	if woke := wakes.Load() - parked; woke != 0 {
		t.Errorf("the drain woke %d times while its room's append was held for %s, want none: its wait woke on something other than the append landing", woke, held)
	}
	appends.let()
	if err := testwait.Receive(t, "Shutdown to return once the room's append was let go", shutdown); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	counting.Store(false)
	if extra := armedBeyond(before, serviceClock.Armed()); len(extra) != 0 {
		t.Errorf("once Shutdown returned the service's clock holds %v beyond what it held before Shutdown, want nothing: a wait of the drain left a timer armed", extra)
	}

	if got := wakes.Load(); got > 3 {
		t.Errorf("the drain woke %d times from the held edit to Shutdown's return, want at most 3", got)
	}
	switch {
	case !committed.Load():
		t.Errorf("the held append's commit was never seen")
	case !started.Load():
		t.Errorf("no settlement started after the held append committed")
	default:
		if between := wakesAtStart.Load() - wakesAtCommit.Load(); between != 1 {
			t.Errorf("the drain woke %d times between its room's append committing and its settlement starting, want once: the landing's wake, on which it settles", between)
		}
	}
	number, markdown, _ := latestDocumentVersion(t, observer, artifactID)
	if number <= versioned || markdown != "after\n" {
		t.Errorf("the drain versioned %q as version %d, want the held edit after version %d", markdown, number, versioned)
	}
}

// armedBeyond is the deadlines of armed that before does not hold, each as often as armed holds
// it more times than before does: what a fake's timers gained since before was read, whatever
// it lost meanwhile.
func armedBeyond(before, armed []time.Time) []time.Time {
	left := slices.Clone(before)
	var gained []time.Time
	for _, at := range armed {
		if index := slices.IndexFunc(left, at.Equal); index >= 0 {
			left = slices.Delete(left, index, index+1)
			continue
		}
		gained = append(gained, at)
	}
	return gained
}
