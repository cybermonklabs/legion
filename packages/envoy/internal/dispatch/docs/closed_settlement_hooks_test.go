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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/poolguard"
)

var closedSettlementTestHooks = TestHooks{Enabled: true}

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

func (f closedSettlementFixture) settlementArmed() bool {
	state := f.service.lockExistingState(f.artifactID)
	if state == nil {
		return false
	}
	defer f.service.unlockState(f.artifactID, state)
	return f.service.isSettleTimerArmed(state.settle)
}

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
		f.service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), "CORE-1")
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

func (f closedSettlementFixture) loadWhileOpen(t *testing.T) {
	t.Helper()
	if err := f.service.warmLiveDocument(context.Background(), f.artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	if !f.settlementArmed() {
		t.Fatal("the room's load armed no settlement of the document it owes")
	}
}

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

type refusalWatch struct {
	failed    atomic.Bool
	failedNow chan struct{}
	closes    atomic.Int64
	parked    chan struct{}
	release   chan struct{}
	once      sync.Once
}

func (w *refusalWatch) let() { w.once.Do(func() { close(w.release) }) }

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

func requireOneRefusalEnding(t *testing.T, logs *storetest.LockedLog) {
	t.Helper()
	if lines := logs.Lines(settlementEndedOnRefusal); strings.Count(lines, "\n") != 1 {
		t.Fatalf("the settlements logged %q:\n%s\nwant exactly one settlement ended on the refused update", settlementEndedOnRefusal, lines)
	}
}

func (f closedSettlementFixture) requireOneRefusalClose(t *testing.T, watch *refusalWatch, alice *docstest.Peer) {
	t.Helper()
	watch.let()
	requireEnds(t, alice, "the close the refusal started closed alice's room")
	waitForRefusedAppendClose(t, f.service)
	if closes := watch.closes.Load(); closes != 1 {
		t.Fatalf("the refusals started %d closes of the room, want one", closes)
	}
}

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
