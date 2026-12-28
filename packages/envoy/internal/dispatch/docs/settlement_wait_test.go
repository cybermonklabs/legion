package docs

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
	testcleanup.Add(t, appends.let)
	service.settlementWoke = func(room string) {
		if room == artifactID && counting.Load() {
			wakes.Add(1)
		}
	}
	service.beforeSettleStart = func(room string) {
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

func appendWaiters(service *Service, room string) int {
	state := service.lockExistingState(room)
	if state == nil {
		return 0
	}
	defer service.unlockState(room, state)
	return state.appendWaiters
}
