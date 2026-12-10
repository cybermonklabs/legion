package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A deploy usually finds someone with a document open, its tab connected to the room with what it
// last typed owed a settlement. Shutdown settles the room while it is still loaded and only then
// closes the editor's connection: ygo's CloseRoom evicts the room as it closes it, and a settlement
// does not load a room during shutdown, so a room closed first would leave the edit unversioned
// until someone next opened the document.
func TestShutdownSettlesARoomWithAnEditorConnectedBeforeClosingIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := newShutdownTestServiceOn(t, database, nil, clocktest.Held(), nil)
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	editor := connectPeer(t, httpServer.URL, artifactID, "alice")
	if err := editor.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}
	typeOver(t, editor, "before", "after")
	waitForSettlementOwed(t, service, artifactID)

	if err := service.Shutdown(testwait.Context(t)); err != nil {
		t.Fatalf("shutdown with an editor connected: %v", err)
	}
	testwait.Receive(t, "the editor's connection to end once Shutdown returned", editor.Ended)
	if number, markdown, authors := latestDocumentVersion(t, database, artifactID); number != 2 || markdown != "after\n" ||
		len(authors) != 1 || authors[0] != (model.Actor{Kind: "user", ID: "alice", Proven: true}) {
		t.Fatalf("the document's latest version is %d holding %q by %v, want version 2 holding the editor's edit, %q, credited to alice",
			number, markdown, authors, "after\n")
	}
	if owed, err := settlementPending(context.Background(), database.Pool, artifactID); err != nil || owed {
		t.Fatalf("the document still owes its settlement (%v) after the shutdown that ran it", err)
	}
}

// An agent's write to a document no room holds loads no room (audit finding 11); it arms the
// document's settlement, whose timer loads the room when it fires. A deploy that stops the process
// inside that delay stops the timer, and Shutdown's own settlement of the document loads the room
// in its place, so the write is versioned before the process exits rather than left to resume.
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

	if err := service.Shutdown(testwait.Context(t)); err != nil {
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

// A browser leaving a room settles what it was owed at once (settleLastPeer), on ygo's disconnect
// goroutine, in place of the timer it stops. Shutdown joins that settlement as it joins a timer's:
// it reports which documents settled, and stops ygo, only once the settlement has returned, and the
// process does not close the store under it.
//
// Shutdown's drain budget runs on Deps.Clock, a fake here (drainClock), so the test ends the budget
// once Shutdown has armed it, rather than waiting nine seconds of real time out. With the budget
// over, Shutdown's own settlement of the room, which waited on the owner row the held settlement
// holds, gives up, and its worker closes the room, whose editor was still connected when Shutdown
// scanned it: the departing browser lets go of the room's record only as its socket ends, after
// the settlement its leaving started (ServeHTTP). That close waits on the room's close gate, which
// the held settlement's repair holds while it commits into the room (roomServer.holdOpen).
// Shutdown joins its room workers under its caller's deadline, and stops accepting work
// (stopAccepting) only once they have returned, as it does before every return. So a close queued
// on the gate behind the repair, while Shutdown has not stopped accepting work, is Shutdown blocked
// on the held settlement past its budget: a state of the service the test reads, not a window of
// real time. A Shutdown that returns at its budget's end never reads so, since it stops accepting
// work before it returns, and fails by name whenever it returns. Whether the settlement had been
// let go when Shutdown answered is read in Shutdown's goroutine at the moment it answers.
func TestShutdownJoinsTheSettlementItsLastBrowserLeavingStarted(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	drainClock := clocktest.New(time.Now())
	service := newShutdownTestServiceWithBudget(t, database, nil, drainClock)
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
	// A block with no id arms the room's settlement, which has to stamp one.
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
	ctx := testwait.Context(t)
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to be stored: %v", err)
	}

	pause.armed.Store(true)
	testwait.Returns(t, "the browser's reader to stop once it closed its socket", browser.Close)
	testwait.Receive(t, "the settlement the browser's leaving owed to stamp the room", pause.held)
	shutdown := shutdownOnTheSide(ctx, service, pause.proceed)
	budget := drainClock.Now().Add(ShutdownDrainBudget)
	drainClock.AwaitArmedAt(t, "Shutdown's drain budget on Deps.Clock", budget)
	testwait.Returns(t, "the admitted browser's awareness query to finish before the drain expires", service.awarenessRelay.sends.Wait)
	drainClock.Advance(ShutdownDrainBudget)
	testwait.Until(t, "Shutdown, its drain budget over, to be joining a room worker whose close waits behind the held settlement's repair", func() (string, bool) {
		select {
		case got := <-shutdown:
			t.Fatalf("Shutdown returned (%v) once its drain budget was over, while the settlement the browser's leaving started was still committing its stamp", got.err)
		default:
		}
		// The repair holds the gate; any holder past it is a close waiting for it.
		holders, stopped := closeGateHolders(service, artifactID), service.stopping.Load()
		return fmt.Sprintf("%d holding or waiting on the room's close gate, Shutdown stopped accepting work: %t", holders, stopped), holders >= 2 && !stopped
	})
	pause.let()
	got := testwait.Receive(t, "Shutdown to return once the settlement the browser's leaving started could go on", shutdown)
	if got.held {
		t.Fatalf("Shutdown answered %v while the settlement the browser's leaving started was still committing its stamp", got.err)
	}
	if got.err != nil {
		t.Fatalf("shutdown under the browser's settlement: %v", got.err)
	}
	// The stamp went with the shutdown's gate, so the document is left to resume, its edit stored.
	if owed, err := settlementPending(context.Background(), database.Pool, artifactID); err != nil || !owed {
		t.Fatalf("the document owes no settlement (%v) after a shutdown that settled nothing", err)
	}
	waitForPersistedProofText(t, database, artifactID, "before\n\nadded\n")
}

// A settlement its timer started runs on the timer's goroutine under the timer's settleWG count.
// Held once its transaction has ended, it holds no lock and no peer's read loop, and the document
// it settled owes nothing, so Shutdown's room workers neither settle the room nor wait on it, and a
// room with no editor connected is not closed. Shutdown's budgeted wait for the settlements under
// way (waitGroup(drainCtx, &s.settleWG)) waits on it only until the drain budget ends; after that,
// Shutdown's join of them (waitSettles) is the one thing that keeps it from returning - stopping
// ygo, and leaving the store to its caller to close - while that settlement still runs.
//
// The settle timer runs at production's delay (DefaultSettle) on Deps.Clock, a fake here
// (drainClock), which the test moves to the timer's deadline to fire it: off the test goroutine
// (StartMove), since the move waits for the settlement it fired and the settlement waits on the
// test. Shutdown's drain budget runs on the same fake, and the test ends it once Shutdown has armed
// it, rather than waiting nine seconds of real time out. Its budget over, Shutdown still has to
// join the timer's settlement, and the budget's end readies no join that does. That join is a state
// of the service the test reads from one snapshot of every goroutine, Shutdown's own parked in
// waitSettles (shutdownParkedInJoin, settlementsJoin), not a window of real time: a Shutdown that
// skips the join answers instead, and fails by name whenever it answers. Whether the settlement had
// been let go when Shutdown answered is read in Shutdown's goroutine at the moment it answers.
func TestShutdownJoinsATimersSettlementUnderWay(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	drainClock := clocktest.New(time.Now())
	service := newShutdownTestServiceWithBudget(t, database, nil, drainClock)
	hold := holdSettlementsPastTheirTransaction(service)
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	// The edit arms the room's settlement at production's settle delay, on the fake, in place of
	// the day the service was given (stagedAhead): the test fires that timer by moving the fake to
	// its deadline, and shortens no timer to do it.
	service.settle = DefaultSettle
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForSettlementOwed(t, service, artifactID)
	ctx := testwait.Context(t)
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to be stored: %v", err)
	}

	// The edit armed the room's settlement a settle delay on. Moving the fake there fires it, so
	// the settlement runs as the timer's own, on the timer's goroutine; the move waits for it, and
	// the hold keeps it until the test lets it go, so the move runs off the test goroutine.
	due := drainClock.Now().Add(DefaultSettle)
	drainClock.AwaitArmedAt(t, "the room's settlement, which the edit armed a settle delay on", due)
	hold.armed.Store(true)
	join := drainClock.StartMove("the move of the fake to the room's settlement's deadline", due)
	testcleanup.Add(t, func() {
		hold.let()
		join(t)
	})
	testwait.Receive(t, "the timer's settlement to end its transaction", hold.held)
	shutdown := shutdownOnTheSide(ctx, service, hold.proceed)
	budget := drainClock.Now().Add(ShutdownDrainBudget)
	drainClock.AwaitArmedAt(t, "Shutdown's drain budget on Deps.Clock", budget)
	drainClock.Advance(ShutdownDrainBudget)
	awaitShutdownParkedIn(t, shutdown, settlementsJoin,
		"the settlements under way (waitSettles)",
		"the timer's settlement was still under way")
	hold.let()
	got := testwait.Receive(t, "Shutdown to answer once the timer's settlement could go on", shutdown)
	join(t)
	if got.held {
		t.Fatalf("Shutdown answered %v while the timer's settlement was still under way", got.err)
	}
	if got.err != nil {
		t.Fatalf("shutdown under the timer's settlement: %v", got.err)
	}
	// The settlement committed before Shutdown began, so the document owes nothing.
	if owed, err := settlementPending(context.Background(), database.Pool, artifactID); err != nil || owed {
		t.Fatalf("the document still owes its settlement (%v) after the timer's settlement committed", err)
	}
	if _, markdown, _ := latestDocumentVersion(t, database, artifactID); markdown != "after\n" {
		t.Fatalf("the document's latest version holds %q, want the timer's settlement's %q", markdown, "after\n")
	}
}

// settlementHold holds a room's next settlement once armed, after its transaction has ended and
// before it returns (Service.afterSettleTransaction): the settlement has committed, holds no lock,
// and still counts as under way.
type settlementHold struct {
	armed   atomic.Bool
	held    chan struct{}
	proceed chan struct{}
	release sync.Once
}

// holdSettlementsPastTheirTransaction installs a settlementHold on service, whose settlements it
// sees from now on.
func holdSettlementsPastTheirTransaction(service *Service) *settlementHold {
	hold := &settlementHold{held: make(chan struct{}), proceed: make(chan struct{})}
	service.afterSettleTransaction = func(string) {
		if hold.armed.CompareAndSwap(true, false) {
			close(hold.held)
			<-hold.proceed
		}
	}
	return hold
}

func (hold *settlementHold) let() {
	hold.release.Do(func() { close(hold.proceed) })
}

// Two of Shutdown's waits, each as shutdownParkedInJoin matches it: the functions of the package a
// goroutine parked in it is in, innermost first, each followed by " < ". Shutdown waits in
// waitGroup in four places: its join of its room workers (waitGroup(ctx, &workers)) and its
// drain's budgeted wait for the settlements under way (waitGroup(drainCtx, &s.settleWG)), both
// called from Shutdown itself, its join of the settlements under way (waitSettles) and its join of
// the evictions (waitEvictions).
const (
	// settlementsJoin is Shutdown's join of the settlements under way, which it makes under its
	// caller's context once it has stopped accepting work (stopAccepting): waitGroup called from
	// waitSettles, which no other of the four is.
	settlementsJoin = "docs.waitGroup < docs.(*Service).waitSettles < docs.(*Service).Shutdown < "
	// workersJoin is Shutdown's join of its room workers, which it makes under its caller's
	// context: waitGroup called from Shutdown itself. Its drain's budgeted wait for the
	// settlements is called from there too, so the match is the join only once the drain budget
	// has ended: that wait selects on drainCtx's Done, closed by then, and a select one of whose
	// cases is ready takes it without parking. A caller reads this one only once the budget is
	// over.
	workersJoin = "docs.waitGroup < docs.(*Service).Shutdown < "
)

// shutdownParkedInJoin reads, from one snapshot of every goroutine (goroutinetest.Traces),
// whether the Shutdown that shutdownOnTheSide started from goroutine starter, the test's own, is
// parked in the wait chain names (settlementsJoin, workersJoin), and names what it saw of that
// goroutine: its header and its functions, innermost first. Each part of the match is needed:
//
//   - its "created by docs.shutdownOnTheSide in goroutine <starter>" line tells this test's
//     Shutdown from another test's: the package's tests run in parallel, each shuts its own service
//     down, and every Shutdown waits in the same functions;
//   - its header's "[select" says it is parked in a select, not running on past one;
//   - its functions from its innermost of the package on, the runtime's left out, beginning with
//     chain say which of Shutdown's waits in waitGroup the select it is parked in is.
func shutdownParkedInJoin(starter uint64, chain string) (string, bool) {
	createdBy := fmt.Sprintf("docs.shutdownOnTheSide in goroutine %d\n", starter)
	for _, stack := range goroutinetest.Traces() {
		header, frames, _ := strings.Cut(stack, "\n")
		if !strings.Contains(frames, createdBy) {
			continue
		}
		// A frame is its function's line, then its file's, which a tab opens; the function is
		// named without its arguments or its package's path.
		var functions []string
		for line := range strings.SplitSeq(frames, "\n") {
			if line == "" || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "created by ") {
				continue
			}
			if arguments := strings.LastIndex(line, "("); arguments >= 0 {
				line = line[:arguments]
			}
			functions = append(functions, line[strings.LastIndex(line, "/")+1:])
		}
		own := functions
		for len(own) > 0 && strings.HasPrefix(own[0], "runtime.") {
			own = own[1:]
		}
		joined := strings.Contains(header, "[select") && strings.HasPrefix(strings.Join(own, " < "), chain)
		return header + " " + strings.Join(functions, " < "), joined
	}
	return fmt.Sprintf("no goroutine that shutdownOnTheSide started from goroutine %d in the snapshot", starter), false
}

// awaitShutdownParkedIn waits until the Shutdown that shutdownOnTheSide started, its drain budget
// over, is parked in the join chain names (settlementsJoin, workersJoin), and fails the test if
// Shutdown answers on shutdown first. It reads goroutinetest.ID() for shutdownParkedInJoin's
// starter, so it runs on the test goroutine that called shutdownOnTheSide. what names the join in
// the wait's text, and whileHeld what was still held when Shutdown answered, in the failure's.
func awaitShutdownParkedIn(t *testing.T, shutdown <-chan shutdownAnswer, chain, what, whileHeld string) {
	t.Helper()
	starter := goroutinetest.ID()
	testwait.Until(t, "Shutdown, its drain budget over, to be parked in its join of "+what, func() (string, bool) {
		select {
		case got := <-shutdown:
			t.Fatalf("Shutdown answered (%v) once its drain budget was over, while %s", got.err, whileHeld)
		default:
		}
		return shutdownParkedInJoin(starter, chain)
	})
}

// shutdownAnswer is what shutdownOnTheSide's Shutdown answered: its error, and held, whether the
// test still held what it lets go by closing released at the moment Shutdown answered.
type shutdownAnswer struct {
	err  error
	held bool
}

// shutdownOnTheSide runs service's Shutdown under ctx on a goroutine of its own and sends what it
// answered on the returned channel, with whether released was still open at the moment it
// answered: read in Shutdown's goroutine as it returns, not sampled from the test's side later.
func shutdownOnTheSide(ctx context.Context, service *Service, released <-chan struct{}) <-chan shutdownAnswer {
	shutdown := make(chan shutdownAnswer, 1)
	go func() {
		err := service.Shutdown(ctx)
		select {
		case <-released:
			shutdown <- shutdownAnswer{err: err}
		default:
			shutdown <- shutdownAnswer{err: err, held: true}
		}
	}()
	return shutdown
}

// An append a room queued before the signal can be slow to store - waiting on its document's lock
// or a slow write - and only that room's settlement can wait on it. Every other room drains, reads
// what it owes and settles on its own, so the quiet document's edit is versioned while the held
// room's append is still outstanding, and the held room alone is left to resume.
//
// Shutdown's drain budget runs on Deps.Clock, a fake here (drainClock): the test ends it once the
// quiet document's settlement has committed inside it, with the held room's append still
// outstanding, rather than waiting nine seconds of real time out.
func TestShutdownSettlesEveryOtherRoomWhileOneRoomsQueuedAppendIsHeld(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	quiet := createIssueDocument(t, database, 1, "quiet")
	held := createIssueDocument(t, database, 2, "held")
	appends := &heldStore{VersionedStore: NewPgVersioned(database), room: held, entered: make(chan struct{}), release: make(chan struct{})}
	drainClock := clocktest.New(time.Now())
	service := newShutdownTestServiceWithBudget(t, database, appends, drainClock)
	// Registered after the service, so it runs before the service's own shutdown: a row that
	// fails while the held room's append is held lets it go, rather than leave that Shutdown's
	// drain waiting on it under a budget that only the test's moves of drainClock end.
	testcleanup.Add(t, appends.let)
	seedServiceText(t, service, quiet, "quiet")
	settleCurrentGeneration(t, service, quiet)
	seedServiceText(t, service, held, "held")
	settleCurrentGeneration(t, service, held)
	editLiveTree(t, service, quiet, replaceRun("quiet", "quiet, edited"))
	waitForSettlementOwed(t, service, quiet)
	ctx := testwait.Context(t)
	if err := service.waitForDurableAppends(ctx, quiet); err != nil {
		t.Fatalf("wait for the quiet document's edit to be stored: %v", err)
	}
	appends.armed.Store(true)
	editLiveTree(t, service, held, replaceRun("held", "held, edited"))
	testwait.Receive(t, "the held room's append to reach the store", appends.entered)

	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(ctx) }()
	budget := drainClock.Now().Add(ShutdownDrainBudget)
	drainClock.AwaitArmedAt(t, "Shutdown's drain budget on Deps.Clock", budget)
	testwait.Until(t, "the quiet document's settlement to commit inside the drain budget, with the held room's append still outstanding", func() (string, bool) {
		select {
		case err := <-shutdown:
			t.Fatalf("Shutdown returned (%v) before the test ended its drain budget, with the quiet document's settlement not committed and the held room's append outstanding", err)
		default:
		}
		owed, err := settlementPending(context.Background(), database.Pool, quiet)
		return fmt.Sprintf("the quiet document owes its settlement: %t (%v)", owed, err), err == nil && !owed
	})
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
	// The held append lands once let go, and the pending-settlement row it writes resumes the
	// held document's settlement in the next process.
	waitForSettlementOwed(t, service, held)
	if number, _, _ := latestDocumentVersion(t, database, held); number != 1 {
		t.Errorf("the held document's latest version is %d, want 1 with its settlement left to the next process", number)
	}
	if !errors.Is(shutdownErr, context.DeadlineExceeded) {
		t.Errorf("Shutdown returned %v, want the held room's append the drain budget did not see through", shutdownErr)
	}
}

// A room that keeps taking writes while Shutdown drains it - not only the one already queued when
// Shutdown scanned the room, but a second recorded only after that scan started - still settles
// within the per-room budget rather than running it out. The live durableAppends counter Shutdown
// waits on has to see every append through, whenever it was recorded. The second write comes from
// a connected editor's own keystroke, not a live-tree injection: an injected write is refused once
// the room is in Shutdown's shutdownRooms set (allowInject, websocket.go), so an editor already
// connected before the scan is the only writer that can land a genuinely new append afterward.
// The barrier on service.shuttingDown makes that ordering deterministic rather than a race the
// goroutine scheduler happens to win (LEGION-501).
//
// The final version cannot prove this order: settlement can also persist unstored room updates
// (Ledger.flushThrough). Compare the append's commit with settlement's start instead.
func TestShutdownSettlesABurstOfAppendsIncludingOneRecordedAfterItsScan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	first := &burstGate{entered: make(chan struct{}), release: make(chan struct{})}
	second := &burstGate{entered: make(chan struct{}), release: make(chan struct{})}
	// afterAppendCommit runs in each append's call, between its commit and its cursor's advance,
	// and the second gate's entry tells the second append's commit from the first's: ygo's
	// persistence worker hands a room's updates to the store one call at a time, so the first has
	// committed before the second reaches its gate.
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
	service := newShutdownTestServiceWithBudget(t, database, appends, drainClock)
	// Each start of a settlement of the room once Shutdown has scanned it notes whether the second
	// append had committed by then; the room's settlement before the burst starts before the scan.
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
	// Registered after the service and the server, so it runs before both: a row that fails while
	// an append is held at its gate lets it go, rather than leave the cleanup's Shutdown waiting on
	// it under a drain budget that only the test's moves of drainClock end.
	testcleanup.Add(t, func() {
		first.let()
		second.let()
	})
	editor := connectPeer(t, httpServer.URL, artifactID, "alice")
	if err := editor.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}

	appends.armed.Store(true)
	editLiveTree(t, service, artifactID, replaceRun("before", "first"))
	testwait.Receive(t, "the first append to reach the store", first.entered)
	if err := editor.AwaitText(t, peerMarkdown, "first\n"); err != nil {
		t.Fatal(err)
	}

	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(testwait.Context(t)) }()
	testwait.Until(t, "Shutdown to have scanned the room", func() (bool, bool) {
		scanned := service.shuttingDown(artifactID)
		return scanned, scanned
	})

	// Only now, deterministically after the scan, does a second write land - the already-connected
	// editor's own keystroke, which Shutdown's inject refusal never reaches.
	typeOver(t, editor, "first", "second")
	testwait.Until(t, "both appends to be recorded as outstanding", func() (int64, bool) {
		outstanding := service.room(artifactID).durableAppends.Load()
		return outstanding, outstanding >= 2
	})
	// Both appends stay queued past the pre-fix 5 s drain budget, and land with time to spare
	// inside the 9 s per-room budget: the budget runs on Deps.Clock, the drain budget's clock,
	// which the test moves seven seconds once Shutdown has armed the budget on it, before it lets
	// the appends go. How long the machine takes between those steps spends none of it.
	budget := drainClock.Now().Add(ShutdownDrainBudget)
	drainClock.AwaitArmedAt(t, "Shutdown's drain budget on Deps.Clock", budget)
	testwait.Returns(t, "the admitted editor's awareness query to finish before the drain moves", service.awarenessRelay.sends.Wait)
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

// A room whose settlement is still rendering when Shutdown's own drain budget (drainCtx) ends
// does not make Shutdown return the settlements-unconfirmed error: Shutdown's wait for its
// per-room workers (waitGroup(ctx, &workers)) runs under the whole outer deadline, not the drain
// budget alone, because a render or commit already under way when the budget ends does not stop
// for it. A commit the expired budget then refuses leaves the document to resume from its
// pending-settlement row, which is a documented, non-error outcome.
//
// What the row needs is that order of events, not a duration. The service, its drain budget and
// Shutdown's own deadline - ShutdownDrainBudget plus the 5 s reserve cmd/dispatch/shutdown.go's
// documentShutdownTimeout adds past it - all run on one fake clock (drainClock), Shutdown's
// deadline under the test binary's own (testwait.Context). The render is held until the test has
// moved that clock 3.4 s past the budget, with 1.6 s of the reserve still to spare, and each wait
// ends on its fact. The test lets the render go only once this test's Shutdown, its budget over,
// is seen parked in its join of the per-room workers, read from one snapshot of every goroutine
// (shutdownParkedInJoin, workersJoin): a Shutdown whose join ran under the drain budget left it as
// the budget ended, and fails by name whenever it answers.
//
// The move comes after the render entered, which is after Shutdown armed drainCtx on the fake, so
// the budget has certainly ended when the render is let go, whatever the machine's speed. The row
// proves that rather than trusting it: a settlement whose commit the budget refused leaves the
// document owing its settlement, so the check at its end fails by name if the render did not
// outlast the budget.
//
// The held render sits inside the settlement's own transaction, on a pooled connection, and the
// database's cleanup waits for every connection to come back (Pool.Close). So the hold is let go
// on every path, a failure included: its release is registered as a cleanup before Shutdown
// starts, and that cleanup runs before the database's own. And whether Shutdown answered while the
// render was still held is read in Shutdown's goroutine at the moment it answers, not sampled from
// the test's side some time later.
func TestShutdownReturnsNilForARenderStillRunningPastItsDrainBudget(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	drainClock := clocktest.New(time.Now())
	service := newShutdownTestServiceWithBudget(t, database, nil, drainClock)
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

	// The document service's own deadline in production, ShutdownDrainBudget and the 5 s reserve
	// past it (cmd/dispatch/shutdown.go's documentShutdownTimeout), on the service's clock.
	shutdownCtx, cancelShutdown := drainClock.WithTimeout(testwait.Context(t), ShutdownDrainBudget+5*time.Second)
	defer cancelShutdown()
	shutdown := shutdownOnTheSide(shutdownCtx, service, release)
	testwait.Receive(t, "the settlement to reach its reconcile hook", entered)
	// The render goes on until the service's clock is 3.4 s past the drain budget: the budget has
	// ended under it, and Shutdown's own deadline is still 1.6 s off. A render or commit already
	// running does not stop the instant drainCtx's deadline passes.
	drainClock.Advance(ShutdownDrainBudget + 3400*time.Millisecond)
	awaitShutdownParkedIn(t, shutdown, workersJoin,
		"the per-room workers while the render is held",
		"the render was still held: its wait for the per-room workers ran under the drain budget, not its whole deadline")
	letGo()

	got := testwait.Receive(t, "Shutdown to answer once the render finished", shutdown)
	if got.held {
		t.Fatalf("Shutdown answered %v while the render was still held: its wait for the per-room workers ran under the drain budget, not its whole deadline", got.err)
	}
	if got.err != nil {
		t.Errorf("Shutdown returned %v, want nil: a render already running when the budget ends should still let its worker return in time", got.err)
	}
	// The control on the hold: a settlement the expired budget refused at its commit leaves the
	// document owing one. A render let go before the budget ended would have committed, and this
	// row would then prove nothing about a budget that ends under a render.
	owed, err := settlementPending(context.Background(), database.Pool, artifactID)
	if err != nil {
		t.Fatalf("read whether the document still owes a settlement: %v", err)
	}
	if !owed {
		t.Fatal("the document owes no settlement after the shutdown: its render did not outlast the drain budget, so this row did not hold one past it")
	}
}

// A settlement that has to write into its room - stamping a block id here - is refused that write
// once Shutdown begins closing the room. Shutdown leaves the document to resume from its
// pending-settlement row, says so at WARN, and counts no settlement failure, which three of would
// fail the room.
func TestShutdownLeavesASettlementThatMustWriteIntoItsRoomToResume(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	logs, logger := testLogger(slog.LevelWarn)
	service := newShutdownTestServiceOn(t, database, nil, nil, logger)
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	// A block with no id arms the room's settlement, which has to stamp one.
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

// newShutdownTestService is a document service whose settlements are staged past the run
// (stagedAhead), so a test's Shutdown is the one that runs them, and whose browsers name their
// person in X-Dispatch-User. appends, when set, stands in for the store's own document
// persistence.
func newShutdownTestService(t *testing.T, database *store.Store, appends VersionedStore) *Service {
	t.Helper()
	return newShutdownTestServiceOn(t, database, appends, nil, nil)
}

// newShutdownTestServiceOn is newShutdownTestService on serviceClock (Deps.Clock), the real clock
// when nil, writing its lines to logger (Deps.Logger), or where the default logger points when
// nil. Its drain ends at the test's give-up (Deps.ShutdownDrainDeadline, testwait.GiveUpAt), on
// the wall clock whatever serviceClock is: a row that reads production's drain budget builds with
// newShutdownTestServiceWithBudget.
func newShutdownTestServiceOn(t *testing.T, database *store.Store, appends VersionedStore, serviceClock clock.Clock, logger *slog.Logger) *Service {
	t.Helper()
	return newShutdownTestServiceDraining(t, database, appends, serviceClock, logger, clock.DeadlineAt(testwait.GiveUpAt(t)))
}

// newShutdownTestServiceWithBudget is newShutdownTestService on drainClock with production's drain:
// Deps.ShutdownDrainDeadline left zero, so Shutdown measures ShutdownDrainBudget on drainClock and
// arms it there, and the budget ends only as the test moves drainClock past it. It is for a row
// that reads that budget armed on its clock or moves the clock past it.
func newShutdownTestServiceWithBudget(t *testing.T, database *store.Store, appends VersionedStore, drainClock *clocktest.Fake) *Service {
	t.Helper()
	return newShutdownTestServiceDraining(t, database, appends, drainClock, nil, clock.Deadline{})
}

// newShutdownTestServiceDraining is the service newShutdownTestServiceOn and
// newShutdownTestServiceWithBudget build, its drain ending at drain (Deps.ShutdownDrainDeadline,
// whose zero value is production's ShutdownDrainBudget on serviceClock).
func newShutdownTestServiceDraining(t *testing.T, database *store.Store, appends VersionedStore, serviceClock clock.Clock, logger *slog.Logger, drain clock.Deadline) *Service {
	t.Helper()
	service := New(Deps{
		Store: database, Persistence: appends, Events: events.NewBroker(),
		Identity:              identity.HeaderIdentity{People: store.NewPgPeopleStore(database.Pool, testSigningKey, nil)},
		Settle:                stagedAhead,
		Clock:                 serviceClock,
		Logger:                logger,
		ShutdownDrainDeadline: drain,
	})
	// A test that already called Shutdown runs this one a second time; it logs its own
	// "left to resume" line but does no second settlement attempt (settleRoomWithin's
	// s.stopping guard returns it almost instantly), so it is a harmless no-op, not a race.
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
	return service
}

// peerMarkdown renders the peer's copy of the document, read under its lock while the room's
// updates apply, or "" while the copy holds no document it can render.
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

// typeOver types replacement over old, the first paragraph's whole text, in one keystroke's
// transaction, and sends the room the update it made.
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

// waitForSettlementOwed waits for the document's pending-settlement row.
func waitForSettlementOwed(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	testwait.Until(t, "the document to owe a settlement", func() (string, bool) {
		owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
		return fmt.Sprintf("owes a settlement: %t (%v)", owed, err), err == nil && owed
	})
}

// closeGateHolders is how many repairs and closes hold room's close gate or wait for it
// (roomServer.gates), none when no gate is kept for the room: a repair committing into the room
// holds the gate (holdOpen) and a close waits for it (closeWhenFree).
func closeGateHolders(service *Service, room string) int {
	service.srv.gatesMu.Lock()
	defer service.srv.gatesMu.Unlock()
	if gate := service.srv.gates[room]; gate != nil {
		return gate.holders
	}
	return 0
}

// latestDocumentVersion is the number, markdown and authors of the document's latest version.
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

// heldStore stores a document's updates as the store does, but holds the held room's next append
// transaction - a batch of its updates, or one alone - once armed, until the test lets it go.
type heldStore struct {
	VersionedStore
	room    string
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *heldStore) let() { s.once.Do(func() { close(s.release) }) }

// hold holds the held room's next append, once armed, until the test lets it go. Both of the
// store's appends of a room's own update go through it: the flush its persistence worker runs
// for a classified update, and the bare append of one no class was recorded for.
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

// burstGate pairs the channel a burstStore closes once an append reaches it with the channel a
// test closes, at most once, to let that append complete.
type burstGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *burstGate) let() { g.once.Do(func() { close(g.release) }) }

// burstStore holds a room's durable append transactions one at a time, in the order they reach the
// store, against the gates a test supplies - standing in for a burst of writes that keeps landing
// while Shutdown drains the room, including ones recorded only after its room scan. Once armed,
// each call consumes the next gate in order; a call past the gates a test supplied is not held.
// This duplicates heldStore's single-gate shape rather than nesting two heldStores
// (outer(inner(...))): heldStore's append calls through to its wrapped store inside the same call
// its gate guards, so an outer heldStore's gate would fire a second time on the first append once
// the inner one releases it and the call reaches the outer wrapper on its way through - a spurious
// second hold on the first append rather than a hold on the second.
type burstStore struct {
	VersionedStore
	room  string
	armed atomic.Bool
	mu    sync.Mutex
	gates []*burstGate
	next  int
}

// hold takes the next gate for a room append, as heldStore.hold does for its one gate.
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
