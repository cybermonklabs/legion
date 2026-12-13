//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// closedSettlementTestHooks is the fixture's test hooks (newClosedSettlementFixtureTo): on, so its
// rows read the room counters (requireRoomCounters, roomFailures). The production build's twin is
// off.
var closedSettlementTestHooks = TestHooks{Enabled: true}

// roomFailures is the times a room of the document failed (RoomCounters.RoomFailures, read for
// settlementState), and whether the counters could be read.
func (f closedSettlementFixture) roomFailures() (int64, bool) {
	counters, err := f.service.RoomCounters(f.artifactID)
	if err != nil {
		return 0, false
	}
	return counters.RoomFailures, true
}

func TestAClosedIssuesOwedSettlementCompletes(t *testing.T) {
	t.Parallel()
	t.Run("AppendInsideTheCloseMargin", settleAnAppendInsideTheCloseMargin)
	t.Run("RoomLoad", settleOnARoomLoad)
	t.Run("Resumption", settleOnTheResumption)
	t.Run("ArmedBeforeTheClose", settleWhatTheCloseStopped)
	t.Run("ReplacedHistory", settleAReplacedHistory)
	t.Run("RefusedUpdateAfterTheMargin", func(t *testing.T) {
		t.Run("TheSettlementsStoreWriteIsRefused", settleAfterItsStoreWriteIsRefused)
		t.Run("TheRoomsPersistenceIsRefusedFirst", settleAfterTheRoomsPersistenceIsRefused)
	})
}

// settlementArmed is whether the document's settlement timer is armed on the service.
func (f closedSettlementFixture) settlementArmed() bool {
	state := f.service.lockExistingState(f.artifactID)
	if state == nil {
		return false
	}
	defer f.service.unlockState(f.artifactID, state)
	return f.service.isSettleTimerArmed(state.settle)
}

// requireNoVersionSince fails unless the document's latest version is still before; where says
// what it was read after.
func (f closedSettlementFixture) requireNoVersionSince(t *testing.T, before int, where string) {
	t.Helper()
	number, markdown, _ := latestDocumentVersion(t, f.database, f.artifactID)
	if number == before {
		return
	}
	holding := ""
	if strings.Contains(markdown, refusedKeystroke) {
		holding = ", which holds the keystroke the closed issue refused"
	}
	t.Fatalf("%s: the document has version %d reading %q%s, want no version past %d while the room that took the refused keystroke stands",
		where, number, markdown, holding, before)
}

// AppendInsideTheCloseMargin: alice's browser types over the document's paragraph while CORE-1 is
// open, and the room's append of that keystroke is held at the store. CORE-1 then closes, and the
// close is recorded on the room (issueOpenChanged): it stops the settlement the keystroke armed, and
// its close of the room waits for that append. Let go, the append reaches the gate after the close,
// which stores it since the room took it before the close (observedBeforeClose), and the append's
// own store arms the document's settlement (scheduleSettleAfterAppend), which settles the keystroke
// on the closed issue.
func settleAnAppendInsideTheCloseMargin(t *testing.T) {
	f := newClosedSettlementFixture(t)
	alice := connectWithScope(t, f.server.URL, f.artifactID, "alice", "read-write", closedSettlementText)
	before := latestVersionNumber(t, f.service, f.artifactID)
	const typed = "Typed while the issue was open."
	holdOneRoomUpdate(t, f.held, func() { typeOver(t, alice, closedSettlementParagraph, typed) })
	f.settleSoon()

	writeIssueClosed(t, f.database, "CORE-1", true)
	recorded := make(chan struct{})
	go func() {
		defer close(recorded)
		f.service.issueOpenChanged(store.WithTransactionTracking(context.Background()), "CORE-1")
	}()
	f.waitFor(t, "the close to be recorded on the room's record", func() bool {
		return recordReadsClosed(f.service, f.artifactID)
	})
	if f.settlementArmed() {
		t.Fatal("the close left the keystroke's settlement armed, so the append's own settlement is not what this case settles with")
	}
	f.held.let()
	wait := roomWait(t)
	select {
	case <-recorded:
	case <-time.After(wait):
		t.Fatalf("the close of CORE-1 had not returned %v after the room's append went on\n%s", wait, f.settlementState())
	}
	f.requireEnds(t, alice, "the close of CORE-1 closed alice's room")

	if markdown := f.requireSettledFromTheStore(t, before); !strings.Contains(markdown, typed) {
		t.Fatalf("the settled version reads %q, want the keystroke the store took inside the close margin", markdown)
	}
}

// loadWhileOpen loads the document's room while CORE-1 is open (warmLiveDocument), and the load
// arms the settlement the document owes, an hour out (onLoadDocument).
func (f closedSettlementFixture) loadWhileOpen(t *testing.T) {
	t.Helper()
	if err := f.service.warmLiveDocument(context.Background(), f.artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	if !f.settlementArmed() {
		t.Fatal("the room's load armed no settlement of the document it owes")
	}
}

// RoomLoad: the document's room is evicted, and CORE-1 closes while the document owes its
// settlement; the close stops the settlement the room's earlier load armed. A reader opening the
// document then loads its room through the socket's admission, and the room's load arms the
// settlement the document owes (onLoadDocument), which settles it on the closed issue.
func settleOnARoomLoad(t *testing.T) {
	f := newClosedSettlementFixture(t)
	f.loadWhileOpen(t)
	closeDocumentRoom(t, f.service, f.artifactID)
	before := latestVersionNumber(t, f.service, f.artifactID)
	setIssueClosedHere(t, f.service, "CORE-1", true)
	if f.settlementArmed() {
		t.Fatal("the close left the document's settlement armed, so the room's load is not what this case settles with")
	}
	if roomResident(f.service, f.artifactID) {
		t.Fatal("a room holds the document before the reader opens it")
	}
	f.settleSoon()

	connectWithScope(t, f.server.URL, f.artifactID, "alice", "readonly", closedSettlementText)
	f.requireSettledFromTheStore(t, before)
}

// Resumption: the document's room is evicted, CORE-1 closes while the document owes its
// settlement, and nobody opens the document. The resumption pass arms the settlement
// (resumeOwedSettlements), which settles the document on the closed issue.
func settleOnTheResumption(t *testing.T) {
	f := newClosedSettlementFixture(t)
	f.loadWhileOpen(t)
	closeDocumentRoom(t, f.service, f.artifactID)
	before := latestVersionNumber(t, f.service, f.artifactID)
	setIssueClosedHere(t, f.service, "CORE-1", true)
	if f.settlementArmed() {
		t.Fatal("the close left the document's settlement armed, so the resumption is not what this case settles with")
	}

	f.resume(t)
	counters := requireRoomCounters(t, f.service, f.artifactID)
	if armed := len(counters.SettlementResumptions); armed != 1 {
		t.Fatalf("the resumption pass armed the closed issue's document %d times, want once", armed)
	}
	f.requireSettledFromTheStore(t, before)
}

// ArmedBeforeTheClose: the document's room loads while CORE-1 is open and arms the settlement the
// document owes an hour out, and CORE-1 closes before it runs. The close stops that settlement
// (closeRecordLocked) and closes the room, and no version is written; the document's
// pending-settlement row keeps the work, and the resumption pass settles the document on the
// closed issue.
func settleWhatTheCloseStopped(t *testing.T) {
	f := newClosedSettlementFixture(t)
	before := latestVersionNumber(t, f.service, f.artifactID)
	f.loadWhileOpen(t)

	setIssueClosedHere(t, f.service, "CORE-1", true)
	if f.settlementArmed() {
		t.Fatal("the close of CORE-1 left the document's settlement armed")
	}
	if number := latestVersionNumber(t, f.service, f.artifactID); number != before {
		t.Fatalf("the document has version %d after the close, want none past %d", number, before)
	}
	if owed, err := settlementPending(context.Background(), f.database.Pool, f.artifactID); err != nil || !owed {
		t.Fatalf("the document owes a settlement after the close = %t (%v), want its pending row kept", owed, err)
	}

	f.resume(t)
	f.requireSettledFromTheStore(t, before)
}

// ReplacedHistory: the document's room loads while CORE-1 is open. CORE-1 then closes in the
// database alone, and a reader's admission records the close on the room's record (authorize)
// without closing the room, so a closed issue's room stays resident. The document's stored history
// is replaced under that room, as a rebuild on another process replaces it (replaceStoredHistory).
// The settlement the resumption arms finds the room on a history no catch-up brings to the head,
// so it closes the room for a reload and arms itself again (reloadReplacedRoom), and the settlement
// of the reloaded room writes the replaced history's version on the closed issue.
func settleAReplacedHistory(t *testing.T) {
	f := newClosedSettlementFixture(t)
	f.loadWhileOpen(t)
	waitForLandedAppends(t, f.service, f.artifactID)
	before := latestVersionNumber(t, f.service, f.artifactID)
	writeIssueClosed(t, f.database, "CORE-1", true)
	reader := connectWithScope(t, f.server.URL, f.artifactID, "alice", "readonly", closedSettlementText)
	requireRecordClosed(t, f.service, f.artifactID)

	const replacement = "Replaced under the closed room."
	replaceStoredHistory(t, f.database, f.artifactID, closedSettlementText+"\n"+replacement+"\n")
	f.resume(t)
	requireEnds(t, reader, "the settlement on the replaced history closed the room for its reload")

	if markdown := f.requireSettledFromTheStore(t, before); !strings.Contains(markdown, replacement) {
		t.Fatalf("the settled version reads %q, want the replaced history's paragraph", markdown)
	}
}

// refusalWatch is what a RefusedUpdateAfterTheMargin order watches of the document's room: failed
// is set, and failedNow closed, once the room fails (beforeFailedEviction); closes counts the closes
// the append gate's refusals start (beforeRefusedAppendClose), and the first of them closes parked
// and waits until the test lets it go (let).
type refusalWatch struct {
	failed    atomic.Bool
	failedNow chan struct{}
	closes    atomic.Int64
	parked    chan struct{}
	release   chan struct{}
	once      sync.Once
}

func (w *refusalWatch) let() { w.once.Do(func() { close(w.release) }) }

// watchRefusals installs f's refusalWatch. The parked close is let go before the service shuts
// down: cleanups run in reverse, and Shutdown joins it (evictions).
func (f closedSettlementFixture) watchRefusals(t *testing.T) *refusalWatch {
	t.Helper()
	watch := &refusalWatch{failedNow: make(chan struct{}), parked: make(chan struct{}), release: make(chan struct{})}
	f.service.beforeFailedEviction = func(room string) {
		if room == f.artifactID && watch.failed.CompareAndSwap(false, true) {
			close(watch.failedNow)
		}
	}
	f.service.beforeRefusedAppendClose = func(string) {
		if watch.closes.Add(1) == 1 {
			close(watch.parked)
			<-watch.release
		}
	}
	testcleanup.Add(t, watch.let)
	return watch
}

// requireNoSettlementFailure fails unless the document's room has not failed and counts no failed
// settlement; where says what it was read after. It is read while the room stands: the room's
// close starts the count over (closeRecordLocked).
func (f closedSettlementFixture) requireNoSettlementFailure(t *testing.T, watch *refusalWatch, where string) {
	t.Helper()
	counters := requireRoomCounters(t, f.service, f.artifactID)
	failures, roomErr := 0, f.service.roomFailure(f.artifactID)
	if state := f.service.lockExistingState(f.artifactID); state != nil {
		failures = state.settleFailures
		f.service.unlockState(f.artifactID, state)
	}
	if watch.failed.Load() || roomErr != nil || counters.RoomFailures != 0 {
		t.Fatalf("%s: the room failed (%d failures counted, %d settlement failures, error %v), want the refused update to fail no room",
			where, counters.RoomFailures, failures, roomErr)
	}
	if failures != 0 {
		t.Fatalf("%s: the document's room counts %d settlement failures, want none for the refused update", where, failures)
	}
}

// requireOneRefusalEnding fails unless exactly one settlement logged that it ended on the update
// the closed issue refused (endOnRefusedUpdate).
func requireOneRefusalEnding(t *testing.T, logs *storetest.LockedLog) {
	t.Helper()
	if lines := logs.Lines(settlementEndedOnRefusal); strings.Count(lines, "\n") != 1 {
		t.Fatalf("the settlements logged %q:\n%s\nwant exactly one settlement ended on the refused update", settlementEndedOnRefusal, lines)
	}
}

// requireOneRefusalClose waits for the room's close the refusal started and fails unless it was
// the one close any refusal started: the settlement and the room's persistence worker take the one
// mark of the room instance (roomInstance.issueCloseStarted), whichever meets the refusal first.
func (f closedSettlementFixture) requireOneRefusalClose(t *testing.T, watch *refusalWatch, alice *docstest.Peer) {
	t.Helper()
	watch.let()
	requireEnds(t, alice, "the close the refusal started closed alice's room")
	waitForRefusedAppendClose(t, f.service)
	if closes := watch.closes.Load(); closes != 1 {
		t.Fatalf("the refusals started %d closes of the room, want one", closes)
	}
}

// RefusedUpdateAfterTheMargin, its first order: the settlement's own store write meets the refusal.
// alice's keystroke reaches the room's persistence, whose append is held before it reaches the gate
// (holdOneRoomUpdate), so the keystroke is still queued and unstored when the settlement the
// resumption arms stores the room's updates through its read (Ledger.flushThrough), and the gate
// refuses that write (ErrIssueClosed). The refusal starts the room's close while the room's own
// append is still held, so it is the settlement's. The settlement ends there: no failure is counted,
// the room does not fail, and no version is written while the room stands. Let go, the room's own
// append is refused too and starts no second close. Once the room has closed, the resumption
// settles the document from the store, without the refused keystroke.
func settleAfterItsStoreWriteIsRefused(t *testing.T) {
	logs, logger := testLogger(slog.LevelInfo)
	f := newClosedSettlementFixtureTo(t, logger)
	watch := f.watchRefusals(t)
	alice := f.admitBeforeTheClose(t)
	before := latestVersionNumber(t, f.service, f.artifactID)
	holdOneRoomUpdate(t, f.held, func() { typeOver(t, alice, closedSettlementParagraph, refusedKeystroke) })

	f.resume(t)
	select {
	case <-watch.parked:
	case <-watch.failedNow:
		f.requireNoSettlementFailure(t, watch, "after the settlement stored the room's updates")
		t.Fatal("the room failed after the settlement stored the room's updates, want the refused update to fail no room")
	case <-time.After(roomWait(t)):
		t.Fatalf("no refusal started the room's close %v after the settlement was armed: its store write of the room's updates met no refusal", roomWait(t))
	}
	f.waitForNoSettlement(t)
	f.requireNoSettlementFailure(t, watch, "after the settlement met the refusal")
	f.requireNoVersionSince(t, before, "after the settlement met the refusal")
	requireOneRefusalEnding(t, logs)

	f.held.let()
	f.requireOneRefusalClose(t, watch, alice)
	f.requireNoVersionSince(t, before, "once the room closed")

	f.resume(t)
	if markdown := f.requireSettledFromTheStore(t, before); strings.Contains(markdown, refusedKeystroke) {
		t.Fatalf("the settled version reads %q, which holds the keystroke the closed issue refused", markdown)
	}
}

// RefusedUpdateAfterTheMargin, its second order: the room's persistence worker meets the refusal
// first. The gate refuses alice's keystroke, the worker takes the room instance's mark and drops the
// keystroke from the room's queue, and the close the refusal starts is held. The room's tree still
// holds the keystroke the store refused, and no store write of a settlement meets it now. The
// settlement the resumption arms reaches the document's lock and ends on the instance's mark
// (roomRefusedUpdate): no failure is counted, the room does not fail, and no version is written
// while the room stands. Once the room has closed, the resumption settles the document from the
// store, without the refused keystroke.
func settleAfterTheRoomsPersistenceIsRefused(t *testing.T) {
	logs, logger := testLogger(slog.LevelInfo)
	f := newClosedSettlementFixtureTo(t, logger)
	watch := f.watchRefusals(t)
	var locked atomic.Int64
	f.service.settleSeams.afterSettleLock = func(room string) {
		if room == f.artifactID {
			locked.Add(1)
		}
	}
	alice := f.admitBeforeTheClose(t)
	before := latestVersionNumber(t, f.service, f.artifactID)
	typeOver(t, alice, closedSettlementParagraph, refusedKeystroke)
	awaitRefusedAppendCloseParked(t, watch.parked)
	if markdown := residentRoomMarkdown(t, f.service, f.artifactID); !strings.Contains(markdown, refusedKeystroke) {
		t.Fatalf("the room reads %q, want the keystroke the store refused still in it, which is what a settlement must not save", markdown)
	}

	f.resume(t)
	waitFor(t, roomWait(t), "the settlement the resumption armed to take the document's lock", func() bool {
		return locked.Load() > 0
	})
	f.waitForNoSettlement(t)
	f.requireNoVersionSince(t, before, "after the settlement ran on the room holding the refused keystroke")
	f.requireNoSettlementFailure(t, watch, "after the settlement ran on the room holding the refused keystroke")
	requireOneRefusalEnding(t, logs)

	f.requireOneRefusalClose(t, watch, alice)
	f.requireNoVersionSince(t, before, "once the room closed")

	f.resume(t)
	if markdown := f.requireSettledFromTheStore(t, before); strings.Contains(markdown, refusedKeystroke) {
		t.Fatalf("the settled version reads %q, which holds the keystroke the closed issue refused", markdown)
	}
}
