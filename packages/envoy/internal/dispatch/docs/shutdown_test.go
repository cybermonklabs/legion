package docs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
			deps := Deps{Store: database, Clock: clocktest.Held(), ShutdownLeavesOwedSettlements: row.leaveOwed}
			var appends *heldStore
			if row.hold {
				appends = &heldStore{VersionedStore: NewPgVersioned(database), room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
				defer appends.let()
				deps.Persistence = appends
			}
			service := newShutdownTestServiceWithDeps(t, deps)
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

func TestShutdownSettlesARoomWithAnEditorConnectedBeforeClosingIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := newShutdownTestService(t, database, nil)
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	editor := connectWriter(t, httpServer.URL, artifactID, "alice")
	if err := editor.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}
	typeOver(t, editor, "before", "after")
	waitForSettlementOwed(t, service, artifactID)

	drainToGiveUp(t, service)
	if err := service.Shutdown(testwait.Context(t)); err != nil {
		t.Fatalf("shutdown with an editor connected: %v", err)
	}
	testwait.Receive(t, "the editor's connection to close after Shutdown returned", editor.Ended)
	if number, markdown, authors := latestDocumentVersion(t, database, artifactID); number != 2 || markdown != "after\n" ||
		len(authors) != 1 || authors[0] != (model.Actor{Kind: "user", ID: "alice", Proven: true}) {
		t.Fatalf("the document's latest version is %d holding %q by %v, want version 2 holding the editor's edit, %q, credited to alice",
			number, markdown, authors, "after\n")
	}
	if owed, err := settlementPending(context.Background(), database.Pool, artifactID); err != nil || owed {
		t.Fatalf("the document still owes its settlement (%v) after the shutdown that ran it", err)
	}
}

func TestShutdownSettlesTheDocumentAColdWriteLeftOwing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := newShutdownTestService(t, database, nil)
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, alice, nil); err != nil {
		t.Fatalf("apply the cold write: %v", err)
	}
	if service.roomHeld(artifactID) {
		t.Fatal("the cold write loaded a room of the document")
	}
	waitForSettlementOwed(t, service, artifactID)

	ctx := testwait.Context(t)
	drainToGiveUp(t, service)
	if err := service.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown with a cold write's settlement owed: %v", err)
	}
	if number, markdown, authors := latestDocumentVersion(t, database, artifactID); number != 2 || markdown != "after\n" ||
		len(authors) != 1 || authors[0] != alice {
		t.Fatalf("the document's latest version is %d holding %q by %v, want version 2 holding the cold write, %q, credited to alice",
			number, markdown, authors, "after\n")
	}
	if owed, err := settlementPending(context.Background(), database.Pool, artifactID); err != nil || owed {
		t.Fatalf("the document still owes its settlement (%v) after the shutdown that ran it", err)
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

func TestShutdownSettlesEveryOtherRoomWhileOneRoomsQueuedAppendIsHeld(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	quiet := createIssueDocument(t, database, 1, "quiet")
	held := createIssueDocument(t, database, 2, "held")
	appends := &heldStore{VersionedStore: NewPgVersioned(database), room: held, entered: make(chan struct{}), release: make(chan struct{})}
	drainClock := clocktest.New(time.Now())
	service := newShutdownTestServiceOn(t, database, appends, drainClock, nil)
	testcleanup.Add(t, appends.let)
	seedServiceText(t, service, quiet, "quiet")
	settleCurrentGeneration(t, service, quiet)
	seedServiceText(t, service, held, "held")
	settleCurrentGeneration(t, service, held)
	editLiveTree(t, service, quiet, replaceRun("quiet", "quiet, edited"))
	waitForSettlementOwed(t, service, quiet)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := service.waitForDurableAppends(ctx, quiet); err != nil {
		t.Fatalf("wait for the quiet document's edit to be stored: %v", err)
	}
	appends.armed.Store(true)
	editLiveTree(t, service, held, replaceRun("held", "held, edited"))
	testwait.Receive(t, "the held room's append to reach the store", appends.entered)

	shutdownCtx := testwait.Context(t)
	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(shutdownCtx) }()
	testwait.Until(t, "the quiet room to settle while the other room's append stays held", func() (int, bool) {
		number, _, _ := latestDocumentVersion(t, database, quiet)
		return number, number == 2
	})
	drainClock.AwaitArmedAt(t, "Shutdown's drain budget", drainClock.Now().Add(ShutdownDrainBudget))
	drainClock.Advance(ShutdownDrainBudget)
	shutdownErr := testwait.Receive(t, "Shutdown to return once its drain budget ended", shutdown)
	appends.let()
	if number, markdown, _ := latestDocumentVersion(t, database, quiet); number != 2 || markdown != "quiet, edited\n" {
		t.Errorf("the quiet document's latest version is %d holding %q, want version 2 holding %q: another room's held append spent its settlement's budget",
			number, markdown, "quiet, edited\n")
	}
	if owed, err := settlementPending(context.Background(), database.Pool, quiet); err != nil || owed {
		t.Errorf("the quiet document still owes its settlement (%v) after the shutdown that ran it", err)
	}
	waitForSettlementOwed(t, service, held)
	if number, _, _ := latestDocumentVersion(t, database, held); number != 1 {
		t.Errorf("the held document's latest version is %d, want 1 with its settlement left to the next process", number)
	}
	if !errors.Is(shutdownErr, context.DeadlineExceeded) {
		t.Errorf("Shutdown returned %v, want the held room's append the drain budget did not see through", shutdownErr)
	}
}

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

// If this test fails because it is brittle, delete it.
func TestShutdownLeavesASettlementThatMustWriteIntoItsRoomToResume(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	logs, logger := testLogger(slog.LevelWarn)
	service := newShutdownTestServiceOn(t, database, nil, nil, logger)
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
	waitForSettlementOwed(t, service, artifactID)
	ctx := testwait.Context(t)
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to be stored: %v", err)
	}
	mark := logs.Len()

	drainToGiveUp(t, service)
	if err := service.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown with a settlement that must stamp its room: %v", err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	failures := state.settleFailures
	state.mu.Unlock()
	if failures != 0 {
		t.Errorf("the refused write counted %d settlement failures, want none", failures)
	}
	output := logs.String()[mark:]
	if !strings.Contains(output, `msg="dispatch: skip shutdown document settlement that has to write into its room" room=`+artifactID) {
		t.Errorf("Shutdown did not log the settlement it left because its room refused the write:\n%s", output)
	}
	if strings.Contains(output, `msg="dispatch: settle document"`) {
		t.Errorf("Shutdown logged the refused write as a settlement failure:\n%s", output)
	}
	if owed, err := settlementPending(context.Background(), database.Pool, artifactID); err != nil || !owed {
		t.Errorf("the document owes no settlement (%v), want it left to resume", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestShutdownLeavesASettlementWhoseCursorLockIsHeldToResume(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed"} {
		t.Run(path, func(t *testing.T) {
			database := lockHashStore(t, storetest.Open(t), path == "shadowed")
			artifactID := createDocument(t, database, "before")
			logs := &logtest.Recorder{}
			service := newShutdownTestServiceOn(t, database, nil, nil, slog.New(logs))
			seedServiceText(t, service, artifactID, "before")
			settleCurrentGeneration(t, service, artifactID)
			editLiveTree(t, service, artifactID, replaceRun("before", "after"))
			waitForSettlementOwed(t, service, artifactID)
			waitForLandedAppends(t, service, artifactID)
			ctx := testwait.Context(t)
			unlock := holdDocumentLock(t, database, artifactID)

			drainToGiveUp(t, service)
			if err := service.Shutdown(ctx); err != nil {
				t.Fatalf("shutdown with the document's cursor lock held: %v", err)
			}
			unlock()
			var causes []error
			for _, record := range logs.Records() {
				if record.Message != "dispatch: skip shutdown document settlement while cursor lock is held" {
					continue
				}
				var room string
				var cause error
				record.Attrs(func(attribute slog.Attr) bool {
					switch attribute.Key {
					case "room":
						room = attribute.Value.String()
					case "error":
						cause, _ = attribute.Value.Any().(error)
					}
					return true
				})
				if room == artifactID {
					causes = append(causes, cause)
				}
			}
			if len(causes) != 1 {
				t.Fatalf("Shutdown logged %d lines leaving the settlement to the held cursor lock, want one: %v", len(causes), causes)
			}
			var refused *pgconn.PgError
			switch cause := causes[0]; {
			case errors.As(cause, &refused):
				t.Errorf("the settlement left at shutdown names SQLSTATE %s (%s), want the held lock: the end of the wait's savepoint was refused in the transaction the wait aborted",
					refused.Code, refused.Message)
			case cause == nil || cause.Error() != "document cursor lock remained held during shutdown":
				t.Errorf("the settlement left at shutdown names %v, want the held lock", cause)
			}
			owed, err := settlementPending(ctx, database.Pool, artifactID)
			if err != nil {
				t.Fatalf("read whether the document owes a settlement: %v", err)
			}
			if !owed {
				t.Error("the document owes no settlement, want it left to resume")
			}
		})
	}
}

func TestAShutdownSettlementsCursorLockWaitHandsItsTransactionBack(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed"} {
		t.Run(path, func(t *testing.T) {
			database := lockHashStore(t, storetest.Open(t), path == "shadowed")
			artifactID := createDocument(t, database, "# First")
			service := newTestServiceOn(t, database)
			service.shutdownRooms.Store(artifactID, struct{}{})
			ctx := testwait.Context(t)
			for _, row := range []struct {
				name         string
				warmed, held bool
			}{
				{"the lock is free", false, false},
				{"the lock is held, on a connection that never ended a wait", false, true},
				{"the lock is held, on a connection that ended a wait that took the lock", true, true},
			} {
				t.Run(row.name, func(t *testing.T) {
					pooled, err := service.store.Pool.Acquire(ctx)
					if err != nil {
						t.Fatalf("acquire the settlement's connection: %v", err)
					}
					conn := pooled.Hijack()
					defer conn.Close(context.Background())
					if row.warmed {
						warm, err := conn.Begin(ctx)
						if err != nil {
							t.Fatalf("begin the warming transaction: %v", err)
						}
						if err := service.lockSettlementCursor(ctx, warm, artifactID); err != nil {
							t.Fatalf("the warming wait for a free lock answered %v, want nil", err)
						}
						if err := warm.Rollback(ctx); err != nil {
							t.Fatalf("roll back the warming transaction: %v", err)
						}
					}
					var prepared bool
					if err := conn.QueryRow(ctx, `select exists(select 1 from pg_prepared_statements where statement = $1)`,
						`release savepoint shutdown_settlement_lock`).Scan(&prepared); err != nil {
						t.Fatalf("read whether the connection holds the release prepared: %v", err)
					}
					if prepared != row.warmed {
						t.Fatalf("the connection holds the release prepared = %v, want %v", prepared, row.warmed)
					}
					if row.held {
						defer holdDocumentLock(t, service.store, artifactID)()
					}
					tx, err := conn.Begin(ctx)
					if err != nil {
						t.Fatalf("begin the settlement's transaction: %v", err)
					}
					defer func() { _ = tx.Rollback(context.Background()) }()
					if _, err := tx.Exec(ctx, `set local lock_timeout = '7s'`); err != nil {
						t.Fatalf("set the transaction's own lock_timeout: %v", err)
					}

					err = service.lockSettlementCursor(ctx, tx, artifactID)
					var refused *pgconn.PgError
					switch {
					case !row.held && err != nil:
						t.Fatalf("the wait for a free lock answered %v, want nil", err)
					case row.held && err == nil:
						t.Fatal("the wait took the lock another connection holds")
					case row.held && errors.As(err, &refused):
						t.Errorf("the wait for a held lock failed with SQLSTATE %s (%s), want the held lock's answer", refused.Code, refused.Message)
					}
					var after string
					switch err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&after); {
					case store.ReadSQLState(err).Is(pgerrcode.InFailedSQLTransaction):
						refused = store.ReadSQLState(err).PgError()
						t.Fatalf("the transaction refused its next statement with SQLSTATE %s (%s): the wait's failure still aborts it",
							refused.Code, refused.Message)
					case err != nil:
						t.Fatalf("read lock_timeout after the wait: %v", err)
					case after != "7s":
						t.Errorf("lock_timeout = %q after the wait, want the transaction's own 7s", after)
					}
					var snapshot string
					switch err := tx.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&snapshot); {
					case store.ReadSQLState(err).Is(pgerrcode.ActiveSQLTransaction):
						refused = store.ReadSQLState(err).PgError()
						t.Errorf("pg_export_snapshot() after the wait failed with SQLSTATE %s (%s): the transaction is still inside the wait's savepoint",
							refused.Code, refused.Message)
					case err != nil:
						t.Fatalf("pg_export_snapshot() after the wait: %v", err)
					}
					if !row.held {
						var taken bool
						if err := service.store.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext($1))`, artifactID).Scan(&taken); err != nil {
							t.Fatalf("try the document's lock from another connection: %v", err)
						}
						if taken {
							t.Error("another connection took the document's lock after the wait took it: the lock did not move to the transaction")
						}
					}
				})
			}
		})
	}
}

func newShutdownTestService(t *testing.T, database *store.Store, appends VersionedStore) *Service {
	t.Helper()
	return newShutdownTestServiceOn(t, database, appends, nil, nil)
}

func newShutdownTestServiceOn(t *testing.T, database *store.Store, appends VersionedStore, serviceClock clock.Clock, logger *slog.Logger) *Service {
	t.Helper()
	return newShutdownTestServiceWithDeps(t, Deps{Store: database, Persistence: appends, Clock: serviceClock, Logger: logger})
}

func newShutdownTestServiceWithDeps(t *testing.T, deps Deps) *Service {
	t.Helper()
	deps.Events = events.NewBroker()
	deps.Identity = headerIdentity(deps.Store)
	deps.Settle = time.Hour
	service := New(deps)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	return service
}

func peerMarkdown(peer *docstest.Peer) string {
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	var rendered string
	peer.Doc.Transact(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			return
		}
		rendered, _ = pmdoc.Render(tree)
	}, nil)
	return rendered
}

func typeOver(t *testing.T, peer *docstest.Peer, old, replacement string) {
	t.Helper()
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	var changeErr error
	if _, err := peer.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		if len(tree.Children) == 0 || len(tree.Children[0].Children) != 1 || tree.Children[0].Children[0].Text != old {
			changeErr = errors.New("the first paragraph does not hold only " + old)
			return
		}
		tree.Children[0].Children[0].Text = replacement
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil || changeErr != nil {
		t.Fatalf("type over %q: %v %v", old, err, changeErr)
	}
}

func typeOverRecorded(t *testing.T, service *Service, artifactID string, peer *docstest.Peer, old, replacement string) {
	t.Helper()
	recorded, unsubscribe := observeBrowserUpdate(t, service, artifactID, peer)
	defer unsubscribe()
	typeOver(t, peer, old, replacement)
	testwait.Receive(t, "the room to record the browser's keystroke", recorded)
}

func waitForSettlementOwed(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the document to owe a settlement", func() (readOrError[bool], bool) {
		owed, err := settlementPending(reading, service.store.Pool, artifactID)
		return readOrError[bool]{Read: owed, Err: err}, err == nil && owed
	})
}

func latestDocumentVersion(t *testing.T, database *store.Store, artifactID string) (int, string, []model.Actor) {
	t.Helper()
	var number int
	var markdown string
	var authors []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select number, coalesce(markdown, ''), authors
		from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&number, &markdown, &authors); err != nil {
		t.Fatalf("read the document's latest version: %v", err)
	}
	var actors []model.Actor
	if err := json.Unmarshal(authors, &actors); err != nil {
		t.Fatalf("decode the latest version's authors: %v", err)
	}
	return number, markdown, actors
}

type heldStore struct {
	VersionedStore
	room    string
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *heldStore) let() { s.once.Do(func() { close(s.release) }) }

func (s *heldStore) hold(room string) {
	if room == s.room && s.armed.CompareAndSwap(true, false) {
		close(s.entered)
		<-s.release
	}
}

func (s *heldStore) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	s.hold(room)
	return s.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
}

func (s *heldStore) AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (persistence.Version, error) {
	s.hold(room)
	return s.VersionedStore.AppendUpdatesWithCredit(ctx, room, updates)
}

type burstGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *burstGate) let() { g.once.Do(func() { close(g.release) }) }

type burstStore struct {
	VersionedStore
	room  string
	armed atomic.Bool
	mu    sync.Mutex
	gates []*burstGate
	next  int
}

func (s *burstStore) hold(room string) {
	if room != s.room || !s.armed.Load() {
		return
	}
	s.mu.Lock()
	var gate *burstGate
	if s.next < len(s.gates) {
		gate = s.gates[s.next]
		s.next++
	}
	s.mu.Unlock()
	if gate != nil {
		close(gate.entered)
		<-gate.release
	}
}

func (s *burstStore) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	s.hold(room)
	return s.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
}

func (s *burstStore) AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (persistence.Version, error) {
	s.hold(room)
	return s.VersionedStore.AppendUpdatesWithCredit(ctx, room, updates)
}
