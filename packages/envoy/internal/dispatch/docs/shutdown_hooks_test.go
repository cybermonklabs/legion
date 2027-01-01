//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roomowner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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

func TestAShutdownThatLeavesOwedSettlementsRunsNoneAndKeepsTheirRows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		leaveOwed bool
		hold      bool
	}{
		{name: "the field set and a document owing a settlement", leaveOwed: true},
		{name: "an append still landing as Shutdown begins", leaveOwed: true, hold: true},
		{name: "the field unset"},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			deps := Deps{Store: database, Clock: clocktest.Held()}
			var appends *heldStore
			if row.hold {
				appends = &heldStore{VersionedStore: NewPgVersioned(database), room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
				defer appends.let()
				deps.Persistence = appends
			}
			service := newShutdownTestServiceWithDeps(t, deps)
			service.leaveOwedOnStop = row.leaveOwed
			seedServiceText(t, service, artifactID, "before")
			settleCurrentGeneration(t, service, artifactID)
			ctx := testwait.Context(t)

			if appends == nil {
				closeDocumentRoom(t, service, artifactID)
				alice := model.Actor{Kind: "user", ID: "alice"}
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, alice, nil); err != nil {
					t.Fatalf("apply the cold write: %v", err)
				}
				waitForSettlementOwed(t, service, artifactID)
				if err := service.Shutdown(ctx); err != nil {
					t.Fatalf("shutdown with a cold write's settlement owed: %v", err)
				}
			} else {
				appends.armed.Store(true)
				editLiveTree(t, service, artifactID, replaceRun("before", "after"))
				testwait.Receive(t, "the append to reach its hold", appends.entered)

				state := service.room(artifactID)
				var shutdownErr error
				done := make(chan struct{})
				go func() {
					defer close(done)
					shutdownErr = service.Shutdown(ctx)
				}()
				testcleanup.Add(t, func() { testwait.Receive(t, "Shutdown to return before cleanup", done) })
				testwait.Until(t, "Shutdown to wait for the held append", func() (int, bool) {
					select {
					case <-done:
						t.Fatalf("Shutdown returned (%v) before draining the held append", shutdownErr)
					default:
					}
					state.mu.Lock()
					waiters := state.appendWaiters
					state.mu.Unlock()
					return waiters, service.shuttingDown(artifactID) && waiters > 0
				})
				appends.let()
				testwait.Receive(t, "Shutdown to return after draining the held append", done)
				if shutdownErr != nil {
					t.Fatalf("shutdown with an append in flight: %v", shutdownErr)
				}
				markdown, err := renderTree(persistedProofTree(t, database, artifactID))
				if err != nil || markdown != "after\n" {
					t.Errorf("stored document after shutdown = %q (%v), want the drained append", markdown, err)
				}
			}

			if owed, err := settlementPending(ctx, database.Pool, artifactID); err != nil || owed != row.leaveOwed {
				t.Errorf("pending settlement after shutdown = %t (%v), want %t", owed, err, row.leaveOwed)
			}
			wantNumber, wantMarkdown := 2, "after\n"
			if row.leaveOwed {
				wantNumber, wantMarkdown = 1, "before\n"
			}
			if number, markdown, _ := latestDocumentVersion(t, database, artifactID); number != wantNumber || markdown != wantMarkdown {
				t.Errorf("latest version after shutdown = %d holding %q, want %d holding %q", number, markdown, wantNumber, wantMarkdown)
			}
		})
	}
}

func TestShutdownGivesUpOwnershipBeforeAnotherProcessTakesIt(t *testing.T) {
	t.Parallel()
	for _, leaveOwed := range []bool{false, true} {
		t.Run(strconv.FormatBool(leaveOwed), func(t *testing.T) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			service := newShutdownTestServiceWithDeps(t, Deps{Store: database})
			service.leaveOwedOnStop = leaveOwed
			seedServiceText(t, service, artifactID, "before")
			settleCurrentGeneration(t, service, artifactID)
			takeQueryOwner(t, service, artifactID)
			ctx := testwait.Context(t)
			before, err := roomowner.Read(ctx, database.Pool, artifactID)
			if err != nil || before.Owner != service.processID {
				t.Fatalf("ownership before shutdown = %+v (%v), want this process", before, err)
			}
			if err := service.Shutdown(ctx); err != nil {
				t.Fatalf("shutdown while still owning the document: %v", err)
			}
			after, err := roomowner.Read(ctx, database.Pool, artifactID)
			if err != nil || after.Owner != "" || after.Fence != before.Fence {
				t.Fatalf("ownership after shutdown = %+v (%v), want no owner at fence %d", after, err, before.Fence)
			}
		})
	}
}

func TestShutdownGivesUpOwnershipAfterASettlementUsesUpItsTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	settling := createIssueDocument(t, database, 1, "before")
	owned := createIssueDocument(t, database, 2, "owned")
	fake := clocktest.New(time.Now())
	service := newShutdownTestServiceOn(t, database, nil, fake, nil)
	seedServiceText(t, service, settling, "before")
	settleCurrentGeneration(t, service, settling)
	takeQueryOwner(t, service, owned)
	editLiveTree(t, service, settling, replaceRun("before", "after"))
	waitForSettlementOwed(t, service, settling)
	waitForLandedAppends(t, service, settling)

	entered, release := make(chan struct{}), make(chan struct{})
	enter := sync.OnceFunc(func() { close(entered) })
	testcleanup.Add(t, sync.OnceFunc(func() { close(release) }))
	service.afterSettleReconcile = func(room string) {
		if room == settling {
			enter()
			<-release
		}
	}

	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Hour)
	testcleanup.Add(t, cancel)
	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(ctx) }()
	testwait.Receive(t, "the settlement to reach its hold", entered)
	fake.AwaitArmedAt(t, "Shutdown's drain budget", fake.Now().Add(ShutdownDrainBudget))
	fake.Advance(time.Hour)
	if err := testwait.Receive(t, "Shutdown to leave the held settlement in time to give up its documents", shutdown); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown past a settlement that never ends = %v, want context.DeadlineExceeded", err)
	}
	standing, err := roomowner.Read(testwait.Context(t), database.Pool, owned)
	if err != nil || standing.Owner != "" {
		t.Fatalf("ownership of the unlocked document after shutdown = %+v (%v), want no owner", standing, err)
	}
}

func TestShutdownReturnsNilForARenderStillRunningPastItsDrainBudget(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	fake := clocktest.New(time.Now())
	service := newShutdownTestServiceOn(t, database, nil, fake, nil)
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForSettlementOwed(t, service, artifactID)
	waitForLandedAppends(t, service, artifactID)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	service.afterSettleReconcile = func(room string) {
		if room != artifactID {
			return
		}
		enteredOnce.Do(func() { close(entered) })
		<-release
	}

	type answer struct {
		err  error
		held bool
	}
	shutdown := make(chan answer, 1)
	shutdownCtx := testwait.Context(t)
	go func() {
		err := service.Shutdown(shutdownCtx)
		select {
		case <-release:
			shutdown <- answer{err: err}
		default:
			shutdown <- answer{err: err, held: true}
		}
	}()
	testwait.Receive(t, "the settlement to reach its reconcile hook", entered)
	fake.AwaitArmedAt(t, "Shutdown's drain budget", fake.Now().Add(ShutdownDrainBudget))
	fake.Advance(ShutdownDrainBudget)
	letGo()

	got := testwait.Receive(t, "Shutdown to answer once the render finished", shutdown)
	if got.held {
		t.Fatalf("Shutdown answered %v while the render was still held: its wait for the per-room workers ran under the drain budget, not its whole deadline", got.err)
	}
	if got.err != nil {
		t.Errorf("Shutdown returned %v, want nil: a render already running when the budget ends should still let its worker return in time", got.err)
	}
	owed, err := settlementPending(context.Background(), database.Pool, artifactID)
	if err != nil {
		t.Fatalf("read whether the document still owes a settlement: %v", err)
	}
	if !owed {
		t.Fatal("the document owes no settlement after the shutdown: its render did not outlast the drain budget, so this row did not hold one past it")
	}
}
