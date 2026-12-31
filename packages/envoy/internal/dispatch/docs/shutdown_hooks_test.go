//go:build testhooks

package docs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roomowner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestShutdownSettlesABurstOfAppendsIncludingOneRecordedAfterItsScan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	first := &burstGate{entered: make(chan struct{}), release: make(chan struct{})}
	second := &burstGate{entered: make(chan struct{}), release: make(chan struct{})}
	var secondCommitted, settleStarted, settleStartedEarly atomic.Bool
	persist := NewPgVersioned(database)
	persist.afterAppendCommit = func(room string, _ persistence.Version) {
		if room != artifactID {
			return
		}
		select {
		case <-second.entered:
			secondCommitted.Store(true)
		default:
		}
	}
	appends := &burstStore{VersionedStore: persist, room: artifactID, gates: []*burstGate{first, second}}
	drainClock := clocktest.New(time.Now())
	service := newShutdownTestServiceOn(t, database, appends, drainClock, nil)
	service.beforeSettleStart = func(room string) {
		if room != artifactID || !service.shuttingDown(room) {
			return
		}
		settleStarted.Store(true)
		if !secondCommitted.Load() {
			settleStartedEarly.Store(true)
		}
	}
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	testcleanup.Add(t, func() {
		first.let()
		second.let()
	})
	editor := connectWriter(t, httpServer.URL, artifactID, "alice")
	if err := editor.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}

	appends.armed.Store(true)
	typeOver(t, editor, "before", "first")
	testwait.Receive(t, "the first append to reach the store", first.entered)

	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(testwait.Context(t)) }()
	waitFor(t, 10*time.Second, "Shutdown to have scanned the room", func() bool {
		return service.shuttingDown(artifactID)
	})

	typeOver(t, editor, "first", "second")
	waitFor(t, 10*time.Second, "both appends to be recorded as outstanding", func() bool {
		return service.room(artifactID).durableAppends.Load() >= 2
	})
	budget := drainClock.Now().Add(ShutdownDrainBudget)
	testwait.Until(t, "Shutdown's drain budget to be armed on Deps.Clock", func() ([]time.Time, bool) {
		armed := drainClock.Armed()
		return armed, slices.ContainsFunc(armed, budget.Equal)
	})
	drainClock.Advance(7 * time.Second)
	first.let()
	testwait.Receive(t, "the second append to reach the store once the first let go", second.entered)
	second.let()

	shutdownErr := testwait.Receive(t, "Shutdown to return once both appends landed", shutdown)
	if shutdownErr != nil {
		t.Errorf("Shutdown returned %v, want nil: the burst should settle within the per-room drain budget", shutdownErr)
	}
	switch {
	case !settleStarted.Load():
		t.Errorf("Shutdown started no settlement of the room")
	case settleStartedEarly.Load():
		t.Errorf("Shutdown's settlement of the room started before the append recorded after its scan committed: its drain did not wait for that append")
	}
	if number, markdown, _ := latestDocumentVersion(t, database, artifactID); number != 2 || markdown != "second\n" {
		t.Errorf("the document's latest version is %d holding %q, want version 2 holding %q", number, markdown, "second\n")
	}
}

func TestShutdownGivesUpOwnershipWhileAnAwarenessSendIsHeld(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := newShutdownTestService(t, database, nil)
	takeQueryOwner(t, service, artifactID)
	entered, release := make(chan struct{}), make(chan struct{})
	enter := sync.OnceFunc(func() { close(entered) })
	testcleanup.Add(t, sync.OnceFunc(func() { close(release) }))
	service.beforeAwarenessResolve = func(string, map[uint64]awarenessEntry) {
		enter()
		<-release
	}
	service.awarenessRelay.record(artifactID, nil, awarenessRemovalOf(t, aliceClient, 3))
	testwait.Receive(t, "the awareness send to reach its hold", entered)

	ctx, cancel := context.WithCancel(testwait.Context(t))
	testcleanup.Add(t, cancel)
	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(ctx) }()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "Shutdown to give up the unlocked document while the awareness send is held", func() (roomowner.Standing, bool) {
		standing, err := roomowner.Read(reading, database.Pool, artifactID)
		if err != nil {
			t.Fatalf("read who owns the document: %v", err)
		}
		return standing, standing.Owner == ""
	})
	cancel()
	if err := testwait.Receive(t, "Shutdown to return while the awareness send is still held", shutdown); err != nil {
		t.Fatalf("shutdown with an awareness send held: %v", err)
	}
}

func TestShutdownJoinsTheSettlementItsLastBrowserLeavingStarted(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	drainClock := clocktest.New(time.Now())
	service := newShutdownTestServiceOn(t, database, nil, drainClock, nil)
	pause := pauseRepairCommits(service)
	testcleanup.Add(t, pause.let)
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	browser := connectPeer(t, httpServer.URL, artifactID, "alice")
	if err := browser.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to be stored: %v", err)
	}

	pause.armed.Store(true)
	browser.Close()
	testwait.Receive(t, "the last browser's settlement to reach the room's stamp commit", pause.held)
	joining := make(chan struct{}, 1)
	service.srv.awaitingCloseGate = func(room string) {
		if room != artifactID {
			return
		}
		signal(joining)
	}
	shutdownCtx := testwait.Context(t)
	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(shutdownCtx) }()
	drainClock.AwaitArmedAt(t, "Shutdown's drain budget", drainClock.Now().Add(ShutdownDrainBudget))
	drainClock.Advance(ShutdownDrainBudget)
	testwait.Until(t, "Shutdown's room close to wait on the browser settlement's held repair gate", func() (string, bool) {
		select {
		case err := <-shutdown:
			t.Fatalf("Shutdown returned (%v) while the settlement the browser's leaving started was still committing its stamp", err)
		default:
		}
		select {
		case <-joining:
			return "Shutdown found the repair gate contended", true
		default:
			return "Shutdown has not reached the held repair gate", false
		}
	})
	pause.let()
	if err := testwait.Receive(t, "Shutdown to return once the last browser's settlement could go on", shutdown); err != nil {
		t.Fatalf("shutdown under the browser's settlement: %v", err)
	}
	if owed, err := settlementPending(context.Background(), database.Pool, artifactID); err != nil || !owed {
		t.Fatalf("the document owes no settlement (%v) after a shutdown that settled nothing", err)
	}
	waitForPersistedProofText(t, database, artifactID, "before\n\nadded\n")
}
