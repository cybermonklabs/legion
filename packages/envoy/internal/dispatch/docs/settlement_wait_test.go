//go:build testhooks

package docs

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it holds every connection of its service's four pools at once, more than the 20 of one test slot.
func TestShutdownsDrainWakesOnceWhenARoomsHeldAppendLands(t *testing.T) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	persist := NewPgVersioned(database)
	seeding := newShutdownTestServiceOn(t, database, persist, clocktest.Held(), nil)
	seedServiceText(t, seeding, artifactID, "before")
	settleCurrentGeneration(t, seeding, artifactID)
	waitForLandedAppends(t, seeding, artifactID)
	if err := seeding.Shutdown(testwait.Context(t)); err != nil {
		t.Fatalf("shut down the service that seeded the document: %v", err)
	}
	versioned, _, _ := latestDocumentVersion(t, database, artifactID)
	observer := storetest.SecondProcess(t, database)
	openEveryConnectionOutsideTheBubble(t, database.Pool)

	testwait.Bubble(t, func(t testing.TB) {
		var committed, started atomic.Bool
		var wakes, wakesAtCommit, wakesAtStart atomic.Int64
		persist.afterAppendCommit = func(room string, _ persistence.Version) {
			if room == artifactID && committed.CompareAndSwap(false, true) {
				wakesAtCommit.Store(wakes.Load())
			}
		}
		appends := &heldStore{VersionedStore: persist, room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
		serviceClock := clocktest.Held()
		service := newShutdownTestServiceOn(t, database, appends, serviceClock, nil)
		testcleanup.Add(t, appends.let)
		service.settlementWoke = func(room string) {
			if room == artifactID {
				wakes.Add(1)
			}
		}
		service.beforeSettleStart = func(room string) {
			if room == artifactID && committed.Load() && started.CompareAndSwap(false, true) {
				wakesAtStart.Store(wakes.Load())
			}
		}

		appends.armed.Store(true)
		editLiveTree(t, service, artifactID, replaceRun("before", "after"))
		testwait.Receive(t, "the room's append to reach the store", appends.entered)
		before := serviceClock.Armed()
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		testcleanup.Add(t, cancel)
		shutdown := make(chan error, 1)
		go func() { shutdown <- service.Shutdown(ctx) }()
		synctest.Wait()
		if waiters := appendWaiters(service, artifactID); waiters != 1 || len(shutdown) != 0 {
			t.Fatalf("with the room's append held, %d drains wait for it and Shutdown returned: %t, want the one drain parked", waiters, len(shutdown) != 0)
		}
		parked := wakes.Load()
		if extra := clocktest.ArmedSince(before, serviceClock.Armed()); len(extra) != 2 {
			t.Errorf("with the drain parked in its wait the service's clock holds %v beyond what it held before Shutdown, want its drain budget and the caller's deadline less the release reserve: a wait that polls arms a timer for each poll", extra)
		}
		const held = 30 * time.Second
		testwait.Idle(t, held, "a poll in the drain's wait on a timer of the time package, which the service's fake clock does not see, would wake it many times in 30 s")
		if woke := wakes.Load() - parked; woke != 0 {
			t.Errorf("the drain woke %d times while its room's append was held for %s, want none: its wait woke on something other than the append landing", woke, held)
		}
		appends.let()
		if err := endsAtOnce(t, shutdown, "Shutdown once the room's append was let go"); err != nil {
			t.Fatalf("shutdown: %v", err)
		}
		if extra := clocktest.ArmedSince(before, serviceClock.Armed()); len(extra) != 0 {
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
	})
	number, markdown, _ := latestDocumentVersion(t, observer, artifactID)
	if number <= versioned || markdown != "after\n" {
		t.Errorf("the drain versioned %q as version %d, want the held edit after version %d", markdown, number, versioned)
	}
}

func openEveryConnectionOutsideTheBubble(t *testing.T, shared *store.Pool) {
	t.Helper()
	ctx := testwait.Context(t)
	const outside = "open a connection of the service's pools outside the bubble, which would own one opened inside it and panic at the pool's close: %v"
	rooms, err := shared.Rooms()
	if err != nil {
		t.Fatalf("open the rooms' pool: %v", err)
	}
	checks, err := shared.DocumentChecks()
	if err != nil {
		t.Fatalf("open the pool of the document checks: %v", err)
	}
	appends, err := shared.RoomAppends()
	if err != nil {
		t.Fatalf("open the pool of the rooms' appends: %v", err)
	}
	for _, pool := range []struct {
		size int32
		open func() (pgx.Tx, error)
	}{
		{shared.Config().MaxConns, func() (pgx.Tx, error) { return shared.Snapshot(ctx) }},
		{rooms.Config().MaxConns, func() (pgx.Tx, error) { return rooms.Snapshot(ctx, 0) }},
		{checks.Config().MaxConns, func() (pgx.Tx, error) { return checks.Snapshot(ctx, 0) }},
	} {
		for range pool.size {
			tx, err := pool.open()
			if err != nil {
				t.Fatalf(outside, err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
		}
	}
	for range appends.Config().MaxConns {
		conn, err := appends.Acquire(ctx)
		if err != nil {
			t.Fatalf(outside, err)
		}
		defer conn.Release()
	}
}
