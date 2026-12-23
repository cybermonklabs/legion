//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/poolguard"
)

// newHeldAppendsService is newTestServiceInstance with the test hooks on, so a test can hold the
// room's browser appends back (HoldRoomPersistence) and have the keystrokes it makes meanwhile
// queue into one batch.
func newHeldAppendsService(t *testing.T, database *store.Store) (*Service, *httptest.Server) {
	t.Helper()
	service := New(Deps{
		Store:     database,
		Events:    events.NewBroker(),
		Identity:  headerIdentity(database),
		Origins:   testOrigins,
		Settle:    time.Hour,
		TestHooks: TestHooks{Enabled: true},
	})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, newTestServer(t, service)
}

// One batch carries the keystrokes a room queued (roomBatchThrough), and an issue can close in
// the middle of such a run. The gate cuts the run at the first update the room took later than
// closeMargin after the close (observedBeforeClose, gateAppend): the prefix the room took in
// time is stored, exactly as those updates would have been stored one transaction each, and the
// rest stays queued and is refused ErrIssueClosed on its own call, which closes the room for its
// issue. Refusing the whole batch would lose the edits made while the issue was open; storing it
// whole would store the edits made after the close.
func TestABatchStraddlingTheIssuesCloseStoresWhatTheRoomTookInTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	alicesRoom := service.srv.GetDoc(artifactID)
	head := storedHead(t, database, artifactID)

	// The room's appends are held until well after both keystrokes, so the first one's call
	// reads the queue with the second in it and runs one batch of the two.
	queued := queueAKeystrokeEachSideOfTheClose(t, database, service, alice, artifactID, "before", 3*closeMargin)
	// The batch of the first keystroke runs through the second: without that this would be two
	// appends of one update each, not one run the close cuts.
	if through, _, _ := service.roomBatchThrough(artifactID, queued[0], false); through != queued[1].seq {
		t.Fatalf("the batch of the first keystroke runs through position %d, not the second keystroke's %d: the two are not one run", through, queued[1].seq)
	}

	requireEnds(t, alice, "the gate refused the keystroke alice made after the close and left her browser connected")
	waitFor(t, roomWait(t), "the batch's admitted prefix to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	if moved := storedHead(t, database, artifactID); moved != head+1 {
		t.Fatalf("the document moved from update %d to %d, want one stored update: the batch's admitted prefix", head, moved)
	}
	stored := storedMarkdown(t, database, artifactID)
	if !strings.Contains(stored, "typed in time") {
		t.Fatalf("the store reads %q, without the keystroke the room took while the issue was open: the batch was refused whole", stored)
	}
	if strings.Contains(stored, "typed after the close") {
		t.Fatalf("the store reads %q, holding the keystroke the room took after the close margin was out", stored)
	}
	if failed.Load() {
		t.Fatal("the refusal of the batch's rest failed the room rather than closing it for its issue")
	}
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", stored)
}

// queueAKeystrokeEachSideOfTheClose closes issue DOC-1 and has alice type two keystrokes over
// from: one the room takes while the close is still within closeMargin, which the gate admits,
// and one it takes after the margin is out, which it refuses. The room's own appends are held for
// hold, so both are still queued when it returns, one run of the two for a batch or a joined
// flush to take, and it answers their classes in the room's commit order. No room sync runs in
// these tests, so nothing tells the room its issue closed in between: the gate is what notices.
func queueAKeystrokeEachSideOfTheClose(t *testing.T, database *store.Store, service *Service, alice *docstest.Peer, artifactID, from string, hold time.Duration) []*queuedClass {
	t.Helper()
	if err := service.HoldRoomPersistence(artifactID, hold); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	writeIssueClosed(t, database, "DOC-1", true)
	typeOver(t, alice, from, "typed in time")
	waitPastCloseMargin(t, database, "DOC-1")
	// Half a margin past the margin: the gate judges the second keystroke's age on this process's
	// clock against the close on the database's, so the two need only run at about the same rate.
	time.Sleep(closeMargin / 2)
	typeOver(t, alice, "typed in time", "typed after the close")
	waitFor(t, roomWait(t), "both keystrokes to be queued on the room", func() bool {
		state := service.lockExistingState(artifactID)
		if state == nil {
			return false
		}
		defer service.unlockState(artifactID, state)
		return len(state.updateClasses) == 2
	})
	state := service.lockExistingState(artifactID)
	queued := slices.Clone(state.updateClasses)
	service.unlockState(artifactID, state)
	return queued
}

// requireStillQueuedAndUnstored fails unless artifactID's room still holds queued, the classes a
// flush read, in order, with none of them marked stored: a transaction whose flush failed and
// rolled back has acknowledged no keystroke to its browser as saved and has dropped none from the
// room's pending state, so each is still the room's own call's to store or refuse.
func requireStillQueuedAndUnstored(t *testing.T, service *Service, artifactID string, queued []*queuedClass) {
	t.Helper()
	for index, class := range queued {
		if class.stored.Load() {
			t.Fatalf("keystroke %d is marked stored by a transaction that stored nothing of the run: the room drops it from its queue though no row holds it", index+1)
		}
	}
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatal("the room keeps no state after the failed flush, so the keystrokes it queued are gone")
	}
	still := slices.Clone(state.updateClasses)
	service.unlockState(artifactID, state)
	if !slices.Equal(still, queued) {
		t.Fatalf("the room's queue holds %d classes after the failed flush, want the %d it read: none of them is dropped", len(still), len(queued))
	}
}

// A transaction that flushes the room's queue before its own write (Ledger.flushThrough: a
// snapshot's or a named version's capture, a repair, the block-id backfill) meets the same gate
// the room's own batch does, and the close can cut its run the same way. The flush then fails with
// ErrIssueClosed and records nothing: its transaction rolls back and stores neither the prefix the
// gate admitted nor the writer's own update, which the writer derives from a room state holding
// the keystroke the gate refused. The run is left exactly as the flush found it - neither
// keystroke marked stored, neither dropped from the room's queue - and the room's own batch
// decides them under the prefix rule (appendRoomTx): the one taken in time is stored, the one
// taken after the margin refused, which closes the room for its issue.
func TestAJoinedFlushTheCloseCutsFailsAndMarksNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	head := storedHead(t, database, artifactID)

	// The room's own appends are held, so both keystrokes are still queued when the joined
	// transaction below flushes them, about two margins in; the hold ends two margins later.
	queued := queueAKeystrokeEachSideOfTheClose(t, database, service, alice, artifactID, "before", 4*closeMargin)

	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the flushing transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := lockDocumentRoom(joined, tx, artifactID); err != nil {
		t.Fatalf("lock the document: %v", err)
	}
	if err := ledger.flushThrough(joined, tx, artifactID, roomPoint{cursor: queued[1].cursor, seq: queued[1].seq}); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("the flush of a run the close cuts = %v, want ErrIssueClosed", err)
	}
	if flush := ledger.flushFor(artifactID); flush != nil && len(flush.classes) != 0 {
		t.Fatalf("the failed flush records %d classes at versions %v, want none: its transaction stores nothing of the run",
			len(flush.classes), flush.versions)
	}
	// The caller's transaction rolls back, as the request that met the error does, and the prefix
	// the gate admitted goes with it.
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the flushing transaction back: %v", err)
	}
	ledger.Discard()
	if moved := storedHead(t, database, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d, want neither keystroke stored: the failed flush left a row behind", head, moved)
	}
	requireStillQueuedAndUnstored(t, service, artifactID, queued)

	// The room's own call stores what it took in time and refuses the rest, which closes the room
	// for its issue and stores nothing more.
	requireEnds(t, alice, "the room's own call refused the keystroke alice made after the close and left her browser connected")
	if moved := storedHead(t, database, artifactID); moved != head+1 {
		t.Fatalf("the document stands at update %d after the room's own call, want %d: the keystroke it took in time", moved, head+1)
	}
	stored := storedMarkdown(t, database, artifactID)
	if !strings.Contains(stored, "typed in time") {
		t.Fatalf("the store reads %q, without the keystroke the room took while the issue was open", stored)
	}
	if strings.Contains(stored, "typed after the close") {
		t.Fatalf("the store reads %q, holding the keystroke the room took after the close margin was out", stored)
	}
}

// A writer of a closed issue's documents flushes the room before its own write, and the close can
// cut that run: while another build serves (serveTwoBuilds), WriteIssueAskStates writes each
// withdrawn ask's state into the document, on the issue's row and owner-verified, through a live
// write whose Ledger.flushThrough stores the room's queued keystrokes first. The gate admits the
// keystroke the room took in time and refuses the one it took after the margin, and the write
// must fail there rather than carry on: its own update is derived from a room that holds the
// refused keystroke, so stored on top of the admitted prefix it would store a document the store
// refused the makings of. Nothing of the run is stored, no ask state with it, and both keystrokes
// are left to the room's own call.
func TestWritingIssueAskStatesOnARunTheCloseCutsStoresNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	serveTwoBuilds(t, database)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
	// Settlement indexes the ask the write withdraws below and writes its state into the block,
	// so what the store holds from here on is what alice's browser connects on.
	settleCurrentGeneration(t, service, artifactID)
	region := blockAskOn(t, service, artifactID, "region")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", storedMarkdown(t, database, artifactID))
	head := storedHead(t, database, artifactID)

	queued := queueAKeystrokeEachSideOfTheClose(t, database, service, alice, artifactID, "Context", 4*closeMargin)

	closer := model.Actor{Kind: "user", ID: "carol"}
	err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		// The issue route holds the issue's owner lock before it writes any document.
		if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
			return fmt.Errorf("lock the issue: %w", err)
		}
		_, err := service.WriteIssueAskStates(ctx, "DOC-1", []model.Ask{withdrawnAsk(region, closer)}, closer, false)
		return err
	})
	if !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("the ask-state write over a run the close cuts = %v, want ErrIssueClosed", err)
	}
	if moved := storedHead(t, database, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d, want nothing stored: the failed write stored the run's admitted prefix, its own update, or both", head, moved)
	}
	if stored := storedMarkdown(t, database, artifactID); strings.Contains(stored, `state="resolved"`) || strings.Contains(stored, "typed in time") {
		t.Fatalf("the store reads %q, want the document as the write found it: a write over a run the close cuts stores nothing", stored)
	}
	requireStillQueuedAndUnstored(t, service, artifactID, queued)

	// The room's own call decides the two under the batch path's prefix rule, as it would had no
	// writer joined them at all.
	requireEnds(t, alice, "the room's own call refused the keystroke alice made after the close and left her browser connected")
	if moved := storedHead(t, database, artifactID); moved != head+1 {
		t.Fatalf("the document stands at update %d after the room's own call, want %d: the keystroke it took in time", moved, head+1)
	}
}

// A room stores one update per keystroke (PersistCoalesceWindow = -1), so a browser typing into
// a room whose issue closed unheard has each keystroke refused on its own (ErrIssueClosed), and
// the room must close once for the burst, however many keystrokes it holds. Here alice's
// appends wait at a gate the test holds (gatedAppends) while she types four times, so all four
// keystrokes are in the room and queued for its persistence before any of them reaches the
// store; opening that gate sends the four to the append gate, which refuses them one after
// another. The first refusal takes the mark of the instance whose append it was and starts the
// close alone (roomInstance.issueCloseStarted, refuseClosedIssueAppend); the three after it
// start nothing.
//
// The mark saves a goroutine and a close pass per refused keystroke, not a close of the wrong
// room: a close that carries an instance closes the room only while the room still holds that
// instance (roomServer.closeOwned), so each close after the first finds the room no longer its
// own, or gone, and closes nothing. What each of them costs instead is a goroutine of its own
// and a pass of the close, and one that reaches a room this instance still holds - the close in
// front of it waiting for a caller inside the room, say - takes the room's record under the
// close gate and writes the record's latest edit source to the document's pending-settlement
// row in a transaction of its own (closeRefusedAppendRoom, closeRecordLocked,
// persistClosedLastActor). The calls the service makes to beforeRefusedAppendClose are the
// closes the refusals started, which the count below takes, so that count reads four without
// the mark and one with it. RoomCloses counts the closes that took a room (roomServer's
// closeHeld), and it reads one either way: the three closes after the first find alice's room
// gone and close nothing. A room the settlement of the closed issue's document loads once hers
// has gone (settleLastPeer runs it as her socket leaves) is no room of theirs either, so the
// reading below is of alice's room, not of whether the service holds one. This test is the
// control, and the room a browser does load into that gap - which such a close must leave
// standing, and must write nothing of - is the room of the two tests below.
func TestABurstOfRefusedKeystrokesClosesItsRoomOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, appends := newGatedServiceInstance(t, database)
	service.hooks = newTestHooks(TestHooks{Enabled: true})
	server := newTestServer(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	var started atomic.Int64
	service.beforeRefusedAppendClose = func(string) { started.Add(1) }
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, service, artifactID)
	alicesRoom := service.srv.GetDoc(artifactID)
	if alicesRoom == nil {
		t.Fatalf("alice's browser loaded no room of %s, so her keystrokes below are typed into none", artifactID)
	}

	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	appends.hold()
	const keystrokes = 4
	typed := "before"
	for stroke := 1; stroke <= keystrokes; stroke++ {
		next := "keystroke " + strconv.Itoa(stroke)
		typeOver(t, alice, typed, next)
		typed = next
	}
	// The room applies each keystroke as it arrives and queues its append behind the gate, in
	// order, so the last of them in the room's own copy says all four are in the room with none
	// of them stored.
	waitFor(t, roomWait(t), "the room to take all four of alice's keystrokes, the last of them "+strconv.Quote(typed), func() bool {
		return strings.Contains(residentRoomMarkdown(t, service, artifactID), typed)
	})
	appends.release()

	requireEnds(t, alice, "the gate refused alice's burst of keystrokes on the closed issue and left her browser connected")
	// Waited for rather than read off the room being gone: ygo takes a room out of its map
	// before it waits for the room's persistence worker, so this close is counted after the
	// room has stopped being resident, and one started behind it later still
	// (waitForRefusedAppendClose).
	waitForRefusedAppendClose(t, service)
	if service.srv.GetDoc(artifactID) == alicesRoom {
		t.Fatalf("the close the refused keystrokes started left alice's room of %s resident", artifactID)
	}
	counters := requireRoomCounters(t, service, artifactID)
	if closes := counters.RoomCloses; closes != 1 {
		t.Fatalf("the service closed a room of %s %d times for a burst of %d refused keystrokes, want once", artifactID, closes, keystrokes)
	}
	if begun := started.Load(); begun != 1 {
		t.Fatalf("the refusals of a burst of %d keystrokes on %s started %d closes, want one", keystrokes, artifactID, begun)
	}
	if failed.Load() {
		t.Fatal("the refusals failed the room rather than closing it for its issue")
	}
}

// A record that reads its issue closed can hold a latest edit source no settlement took, and the
// close the append gate's refusal makes moves it to the document's pending-settlement row: what
// marked the record closed wrote that flag alone, with no close behind it to move the source
// (holdForAdmission, closeRefusedAppendRoom, persistLastActor, lastActorPersisted). Here alice
// opens the document on an open issue, so her connect loads the room and is admitted writable, a
// scope ygo fixes at her admission; her edit is then recorded as a landed browser edit records
// it - a durable pending author and the record's latest edit source, with no settlement to take
// it, this service's Settle being an hour (recordActor). The issue closes with nothing notified,
// as a listener's redial leaves it (this test runs no room sync), and bob's connect is what
// records that close on the record: his admission reads the issue closed and records that read
// there, while his connect loads nothing, the room being resident, so the source the record
// holds stands (holdForAdmission, authorize). That is why the record reads closed under alice's
// writable socket; were it left reading open, the refusal below would be what marked it, and the
// move this test reads - a close meeting a record that already reads closed - would not be
// staged at all (requireRecordClosed).
//
// Bob then closes his tab, the issue is set back far enough for the update's age to decide it,
// and the gate refuses alice's keystroke (ErrIssueClosed), whose close finds the record already
// reading closed. Alice is the one browser left in the room, so her refused keystroke credits
// her and nobody else (connectedCreditLocked), which is the actor her recorded edit already
// left on the record; with bob still in the room the keystroke would credit nobody and leave
// the record holding none.
//
// Without the move the row keeps the latest edit source of the last append that landed, the
// seed's own user:seed, and the last assertion below fails reading that actor instead of
// alice. The close writes that row after it has closed the room and outside the room's close
// gate, since the write takes the document's advisory lock (closeRefusedAppendRoom,
// persistClosedLastActor), so the read below waits for the close's own goroutine to have
// finished rather than for the room to have gone (evictions, waitForRefusedAppendClose). The
// service's settlements are held from the close on (holdSettlementsOnceArmed): alice's socket
// leaving the closed room runs one at once (settleLastPeer), which settles the closed issue's
// document, as it should, and can take the row before the read below gets to it.
func TestTheAppendGatesCloseMovesTheRecordsLatestEditSourceToThePendingSettlementRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict the room the seed loaded: %v", err)
	}

	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	// Her connect's own append changes no content; it lands before the edit below is recorded,
	// so the record and the row hold that edit's source alone.
	waitForLandedAppends(t, service, artifactID)
	alicesRoom := service.srv.GetDoc(artifactID)
	editor := model.Actor{Kind: "user", ID: "alice", Proven: true}
	service.recordActor(t, artifactID, editor)
	// A landed browser edit's staging writes the document's pending-settlement row as well as
	// the record (recordActor), and the move this test reads is the close's. So the row is put
	// back to the source the seed's append left on it, user:seed: the reading below then finds
	// somebody other than alice, and the close is what puts her there.
	recordRowEditSource(t, service, artifactID, model.Actor{Kind: "user", ID: "seed"})

	holdSettlements()
	writeIssueClosed(t, database, "DOC-1", true)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "before\n")
	requireRecordClosed(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, editor)
	owed, named, err := readOwedSettlement(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's pending settlement before the close: %v", err)
	}
	if !owed {
		t.Fatalf("the document owes no settlement before the close, so its row is not the one a landed edit left behind")
	}
	if named != nil && *named == editor {
		t.Fatalf("the pending-settlement row already names %+v as the latest editor, so the close below is not what puts her there", editor)
	}

	// Bob closes his tab, so alice is the one browser in the room when she types and the
	// keystroke's credit names her (connectedCreditLocked). The record's source and the
	// keystroke's credit are then the same actor, and which of the two the record holds at the
	// close does not decide the row below.
	bob.Close()
	waitFor(t, roomWait(t), "the record of the room to hold alice's browser alone", func() bool {
		return connectedBrowsers(service, artifactID) == 1
	})

	// Closed far enough back that the gate judges alice's keystroke by its age alone: inside the
	// margin it stores a browser's update whatever its age (observedBeforeClose).
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "before", "typed after the close")
	requireEnds(t, alice, "the gate refused alice's keystroke on the room whose record reads its issue closed and left her browser connected")
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	waitForRefusedAppendClose(t, service)
	owed, named, err = readOwedSettlement(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's pending settlement after the close: %v", err)
	}
	if !owed || named == nil || *named != editor {
		t.Fatalf("the pending-settlement row of %s names %+v as its latest editor (owed=%t), want %+v: the gate's close left the record's source behind",
			artifactID, named, owed, editor)
	}
}

// A close the append gate's refusal started must put no older edit source back on the document's
// pending-settlement row. It reads the source off the room's record under the room's close gate
// and writes it to the row after the close and outside that gate, since that write takes the
// document's advisory lock (closeRefusedAppendRoom, closeRecordLocked, persistClosedLastActor).
// The issue can reopen inside that window and a newer room can load: ygo takes a room out of its
// map before CloseRoom waits for the room's persistence worker, and the gate goes between the
// tries a room a caller is inside costs (closeWhenFree). That room's browser edit writes its own
// source to the same row when its append lands, and the late write put the older source back
// over it, so the settlement the document owes named the person whose edit is not the latest.
//
// Here alice types into a writable room on an open issue: her keystroke lands and leaves her on
// the record as the latest edit source and on the row, with no settlement to take either, this
// service's Settle being an hour (connectedCreditLocked). The issue then closes unheard, as a
// listener's redial leaves it (this test runs no room sync), far enough back for the update's
// age to decide it, and the gate refuses her next keystroke (ErrIssueClosed); the close that
// refusal starts reads alice off the record and closes the room. It is held where it has closed
// the room and has the row still to write: the room server runs afterClose there, inside the
// close gate, once ygo's CloseRoom has returned (roomServer.closeHeld, parkCloseAfterRoomClosed).
//
// While it is held the issue reopens in the database, still unheard, and bob's connect loads the
// room again, a new instance under the same name (instanceOf, GetDoc) with a writable browser in
// it, since his connect reads the issue open. He is the one browser in that room, so his
// keystroke credits him and nobody else (connectedCreditLocked); it is stored, and its append
// writes him to the row. The test reads that row back before it lets the close go: until the row
// names bob there is no older source for the close to put back, and the readings after it would
// hold whether the close wrote or not.
//
// The issue then closes a second time, notified to this process and handed to it on a goroutine
// of its own: that close marks the record closed again, writes the source the record holds -
// bob's - to the row that already names him, takes it off the record, and only then queues on the
// room's close gate, which the parked close holds (setRoomIssueOpen, closeWhenFree,
// closeIssueBehindAParkedClose). What refuses the parked close's write is the row: bob's
// keystroke's append wrote his name over alice's and stamped the row an age no reading taken
// before it holds (updateOwedStatement), so the write's own reading of the row disagrees with the
// snapshot whatever the record says. The credit sequence that keystroke moved refuses the write
// beside the row, and a guard holding neither puts alice back over bob. The run where the
// sequence refuses a write the row's own facts cannot is its own test
// (TestACloseForARefusedAppendWritesNoPendingSettlementRowWhereTheRecordsSourceAloneMoved).
//
// Bob's edit is then recorded on the record again, as a landed browser edit of his records it
// (recordActor): the second close took that source to the row, and a record holding no source,
// whose room is closing, is forgotten rather than kept (unusedLocked) - the write would then be
// refused by the record's absence, and the readings below would hold whatever the guard compares.
//
// The close is then let go and waited for (evictions, waitForRefusedAppendClose). The row must
// still name bob: the write reads the room's record under the document's advisory lock and
// commits nothing unless that record still reads closed at the credit sequence the source was
// read at, which bob's keystroke moved past, and unless the row still reads as it did, where it
// now names bob and named alice then (persistLastActor, recordClosedAt,
// settlementRowFacts.unchangedSince). Bob's record must still hold him as its latest edit source
// and still read the issue closed: a close whose row write is refused clears neither, since
// clearing is what a written row buys (persistClosedLastActor, lastActorPersisted).
//
// The service's settlements are held from the first close on (holdSettlementsOnceArmed): alice's
// socket leaving the closed room runs one at once (settleLastPeer), which settles the closed
// issue's document, as it should, and can load the document into a room of its own before bob's
// and take the row this test reads.
func TestACloseForARefusedAppendLeavesThePendingSettlementRowTheRoomThatLoadedInBetweenWrote(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	refused := service.instanceOf(service.srv.GetDoc(artifactID))
	if refused == nil {
		t.Fatalf("the service lists no instance for the room of %s alice is in", artifactID)
	}
	// Alice's connect makes a durable append of its own that changes no content; it lands before
	// the head is read, so the head stands still unless her keystroke moves it.
	waitForLandedAppends(t, service, artifactID)
	head := storedHead(t, database, artifactID)
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	typeOver(t, alice, "before", "alice typed")
	waitFor(t, roomWait(t), "alice's keystroke on the open issue to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	waitForLandedAppends(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	requirePendingSettlementActor(t, service, artifactID, alicesEdit,
		"alice's keystroke landed on the open issue, before the close reads her off the record")
	parked, release := parkCloseAfterRoomClosed(service, artifactID)

	holdSettlements()
	// Closed far enough back that the gate judges alice's next keystroke by its age alone: inside
	// the margin it stores a browser's update whatever its age (observedBeforeClose).
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "alice typed", "alice typed after the close")
	awaitRefusedAppendCloseParked(t, parked)
	requireEnds(t, alice, "the close the gate's refusal started closed the room and left alice's browser connected")
	if roomResident(service, artifactID) {
		t.Fatalf("a room of %s is resident while the close is parked after it closed the room, so bob loads no new instance", artifactID)
	}
	// The parked close holds a snapshot of the record to write, and that snapshot names alice:
	// the record reads closed, which here only this close can have made it read - the issue
	// closed unheard, the room loaded while it was open, and the gate's close records its own
	// read under the gate before it closes the room (closeRefusedAppendRoom, recordIssueLocked) -
	// and the source it read is the alice the record still holds, nothing having moved it since.
	// A close holding no snapshot, or one holding none of its own, writes no row whatever the
	// guard does, and the readings below would hold on their own.
	requireRecordClosed(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	// The credit sequence that snapshot was read at, which bob's keystroke below must move: the
	// second close leaves the record reading closed again, so the sequence is the half of the
	// record's reading that stands against this write (recordClosedAt).
	creditSeq := recordCreditSeq(t, service, artifactID)

	writeIssueClosed(t, database, "DOC-1", false)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "read-write", "alice typed\n")
	reloaded := service.instanceOf(service.srv.GetDoc(artifactID))
	if reloaded == nil || reloaded == refused {
		t.Fatalf("the room of %s bob loaded holds the instance whose append was refused, so nothing here is tested", artifactID)
	}
	// Bob's connect makes a durable append of its own that changes no content, and alice's socket
	// leaves the record behind her closed room: both are waited for, so the row his keystroke
	// writes is the last word on it and the keystroke's credit names him alone.
	waitForLandedAppends(t, service, artifactID)
	waitFor(t, roomWait(t), "the record of the room that loaded while the close waited to hold bob's browser alone", func() bool {
		return connectedBrowsers(service, artifactID) == 1
	})
	bobsEdit := model.Actor{Kind: "user", ID: "bob", Proven: true}
	typeOver(t, bob, "alice typed", "bob typed while the close waited")
	waitFor(t, roomWait(t), "bob's keystroke to write him to the pending-settlement row of "+artifactID, func() bool {
		named := pendingSettlementActor(t, service, artifactID)
		return named != nil && *named == bobsEdit
	})
	requireRecordLastActor(t, service, artifactID, bobsEdit)
	requireRecordOpen(t, service, artifactID)

	handled := closeIssueBehindAParkedClose(t, service, "DOC-1", artifactID)
	waitFor(t, roomWait(t), "the second close to take bob off the record, which is its write of him to the row", func() bool {
		return recordLastActor(service, artifactID) == nil
	})
	requirePendingSettlementActor(t, service, artifactID, bobsEdit,
		"the second close wrote the source its record held, bob's, to the row")
	service.recordActor(t, artifactID, bobsEdit)
	if moved := recordCreditSeq(t, service, artifactID); moved == creditSeq {
		t.Fatalf("the record of %s still stands at credit sequence %d, the one the parked close read its source at: bob's keystroke and his recorded edit must move it, or the write below is refused by the record's flag alone",
			artifactID, moved)
	}

	close(release)
	waitForRefusedAppendClose(t, service)
	awaitNotifiedClose(t, handled)
	requirePendingSettlementActor(t, service, artifactID, bobsEdit,
		"the close let go once the room that loaded while it waited had written the row and the second close had marked the record closed again")
	requireRecordLastActor(t, service, artifactID, bobsEdit)
	requireRecordClosed(t, service, artifactID)
}

// A close the append gate's refusal started must write back no row a settlement took while it
// waited. Its record cannot tell it that one did: a settlement deletes the document's
// pending-settlement row and clears the latest edit source the record of the room it settled
// held, and a settlement on another task moves neither the closed flag nor the credit sequence of
// this record, so the close finds the record reading exactly as it left it (recordClosedAt). The
// row's own facts are what moved, and the write reads them again under the document's advisory
// lock before it commits (settlementRowFacts.unchangedSince, persistLastActor).
//
// Here alice types into a writable room on task A: her keystroke lands and leaves her on the
// record as the latest edit source and on the row, with no settlement to take either, this
// service's Settle being an hour (connectedCreditLocked). The issue then closes unheard, as a
// listener's redial leaves it (neither task here runs a room sync), far enough back for the
// update's age to decide it, and the gate refuses her next keystroke (ErrIssueClosed); the close
// that refusal starts reads alice off the record and closes the room, and is held where it has
// closed the room and has the row still to write (parkCloseAfterRoomClosed).
//
// While it is held the issue reopens in the database and task B, a second Dispatch process on the
// same database, loads the document and settles it: that settlement credits alice's edit with a
// version and takes the row (clearSettlementPending). Task A hears none of it - no room sync, and
// no room of the document loads there - so its record still reads the issue closed at the credit
// sequence alice's refused keystroke left it at, and still holds her as its latest edit source.
// That is the record the one-process run of this reaches through a second close: a room loads
// after the reopen, its settlement empties the record as well as the row, and the close that
// follows snapshots no source, writes nothing, and leaves the record reading closed at the
// sequence the first close read it at (setRoomIssueOpen, INFRA-1470).
//
// The close is then let go and waited for (evictions, waitForRefusedAppendClose). The document must
// owe no settlement at all: a row put back here owes one for an edit task B's version has already
// credited alice with, and names as the document's latest editor a person who has not edited it
// since. The record keeps her and keeps reading closed, as a refused write leaves both, since
// clearing is what a written row buys (persistClosedLastActor, lastActorPersisted).
//
// Task A's settlements are held from the close on (holdSettlementsOnceArmed): alice's socket
// leaving the closed room runs one at once (settleLastPeer), which settles the closed issue's
// document, as it should, and would load a room of it on task A and clear the record this test
// reads, or take a row the close wrote back before the read below sees it.
func TestACloseForARefusedAppendWritesNoPendingSettlementRowASettlementTookWhileItWaited(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, serverA := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, taskA)
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	// Alice's connect makes a durable append of its own that changes no content; it lands before
	// the head is read, so the head stands still unless her keystroke moves it.
	waitForLandedAppends(t, taskA, artifactID)
	head := storedHead(t, database, artifactID)
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	typeOver(t, alice, "before", "alice typed")
	waitFor(t, roomWait(t), "alice's keystroke on the open issue to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	waitForLandedAppends(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	requirePendingSettlementActor(t, taskA, artifactID, alicesEdit,
		"alice's keystroke landed on the open issue, before the close reads her off the record")
	parked, release := parkCloseAfterRoomClosed(taskA, artifactID)

	holdSettlements()
	// Closed far enough back that the gate judges alice's next keystroke by its age alone: inside
	// the margin it stores a browser's update whatever its age (observedBeforeClose).
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "alice typed", "alice typed after the close")
	awaitRefusedAppendCloseParked(t, parked)
	requireEnds(t, alice, "the close the gate's refusal started closed the room and left alice's browser connected")
	// What the parked close holds: alice on a record reading closed, and a row naming her. A close
	// holding no source writes no row whatever the guard does, and the readings below would hold
	// on their own.
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	// The credit sequence that snapshot was read at. Nothing here moves it again, so the record
	// half of the guard passes at the write and the row's facts are what refuse it
	// (recordClosedAt).
	creditSeq := recordCreditSeq(t, taskA, artifactID)
	requirePendingSettlementActor(t, taskA, artifactID, alicesEdit,
		"the close parked with that row still to write")

	writeIssueClosed(t, database, "DOC-1", false)
	taskB, _ := newTestServiceInstance(t, database)
	settleTheDocumentNow(t, taskB, artifactID)
	// The settlement on the other task left task A's record where it was: a close that reads it
	// now reads what the parked close read, which is the whole case.
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	if moved := recordCreditSeq(t, taskA, artifactID); moved != creditSeq {
		t.Fatalf("the record of %s stands at credit sequence %d, want %d, the one the close read its source at: the write below would be refused by the record rather than by the row",
			artifactID, moved, creditSeq)
	}

	close(release)
	waitForRefusedAppendClose(t, taskA)
	requireNoPendingSettlement(t, taskA, artifactID,
		"the close let go once the settlement on the other task had taken the row it read")
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
}

// A close for a closed issue whose snapshot read no row writes none. A document that owes no
// settlement has no settlement for a source to name, and the row such a write puts back owes a
// version for an edit a settlement has already covered, naming an editor who has not touched
// the document since (persistLastActor, persistClosedLastActor). The row's own facts cannot
// refuse that write: they read the same at both ends of the close's window while the document
// is not the one it read - no row at the snapshot, an append writes one, the settlement that
// covers it takes it away, and at the write there is no row again - since whether a row is
// there, the age it carries and the source it names are a reading of a row, and there is no row
// to read. Nor can the record, which neither a settlement nor another process's append moves
// (settlementRowFacts.unchangedSince, recordClosedAt).
//
// Here the document is settled before anything else, so it owes nothing and holds no row; alice's
// edit is then recorded on task A's record as a landed browser edit records it - a durable
// pending author and the record's latest edit source, with no settlement to take it, this
// service's Settle being an hour (recordActor) - and the row that edit writes is deleted again,
// as the settlement before it left the document (clearPendingSettlementRow), which leaves the
// close a source to write and the document still without a row. The issue closes unheard, as a
// listener's redial leaves it (neither task here runs a room sync), far enough back for the
// update's age to decide it, and the gate refuses alice's keystroke (ErrIssueClosed), whose
// append stores nothing and leaves the document where it was (gateAppend). The close that
// refusal starts reads no row and alice off the record, closes the room, and is held where it
// has closed the room and has still to write (parkCloseAfterRoomClosed).
//
// While it is held the issue reopens in the database and task B, a second Dispatch process on the
// same database, writes carol's edit and settles the document: the write puts a row naming carol
// there and moves the stored document, and the settlement credits that edit with a version and
// takes the row away again. Task A hears none of it, so its record still reads the issue closed
// at the credit sequence alice's refused keystroke left it at, and the write meets a document
// with no row, as its snapshot did, with carol's edit landed and versioned in between.
//
// The close is then let go and waited for (evictions, waitForRefusedAppendClose). The document must
// owe no settlement: a row put back here names alice on a document carol edited last and task B's
// settlement has already versioned.
//
// Task A's settlements are held from the close on (holdSettlementsOnceArmed): alice's socket
// leaving the closed room runs one at once (settleLastPeer), which settles the closed issue's
// document, as it should, and would clear the record this test reads, or take a row the close
// wrote back before the read below sees it.
func TestACloseForARefusedAppendWritesNoPendingSettlementRowWhereItsSnapshotReadNone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, serverA := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, taskA)
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	// The seed's row and the one alice's connect left behind it are settled away before the close
	// reads anything: her connect makes a durable append of its own that changes no content, and
	// every append marks the document owed (updateOwedStatement).
	waitForLandedAppends(t, taskA, artifactID)
	settleTheDocumentNow(t, taskA, artifactID)
	requireNoPendingSettlement(t, taskA, artifactID, "the settlement before the close")
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	taskA.recordActor(t, artifactID, alicesEdit)
	// A landed browser edit's staging writes the row that edit leaves (recordActor), and a
	// document owing no settlement is the state this test stages: the row goes again, so the
	// close reads none, as the settlement above left the document.
	clearPendingSettlementRow(t, taskA, artifactID)
	requireNoPendingSettlement(t, taskA, artifactID, "the row alice's recorded edit wrote, deleted as the settlement before it left the document")
	head := storedHead(t, database, artifactID)
	parked, release := parkCloseAfterRoomClosed(taskA, artifactID)

	holdSettlements()
	// Closed far enough back that the gate judges alice's keystroke by its age alone: inside the
	// margin it stores a browser's update whatever its age (observedBeforeClose).
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "before", "alice typed after the close")
	awaitRefusedAppendCloseParked(t, parked)
	requireEnds(t, alice, "the close the gate's refusal started closed the room and left alice's browser connected")
	// What the parked close holds: alice on a record reading closed, and no row at all, the
	// reading that refuses its write below.
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	// The credit sequence that snapshot was read at. Nothing here moves it again, so the record
	// half of the guard passes at the write, and the write is refused for the one reading left:
	// its snapshot read no row (recordClosedAt, persistLastActor).
	creditSeq := recordCreditSeq(t, taskA, artifactID)
	requireNoPendingSettlement(t, taskA, artifactID, "the close parked with the record's source still to write")
	if stored := storedHead(t, database, artifactID); stored != head {
		t.Fatalf("the stored head of %s is %d, want %d: the refused keystroke stored nothing, so the document stands where it stood when the close read no row",
			artifactID, stored, head)
	}

	writeIssueClosed(t, database, "DOC-1", false)
	taskB, _ := newTestServiceInstance(t, database)
	carolsEdit := model.Actor{Kind: "user", ID: "carol"}
	writeThroughLedger(t, taskB, artifactID, carolsEdit, "Carol typed on the other task.\n", withoutVersion)
	requirePendingSettlementActor(t, taskB, artifactID, carolsEdit,
		"carol's write on the other task, whose row the settlement below takes")
	settleTheDocumentNow(t, taskB, artifactID)
	requireNoPendingSettlement(t, taskB, artifactID, "the settlement of carol's write on the other task")
	if stored := storedHead(t, database, artifactID); stored <= head {
		t.Fatalf("the stored head of %s is %d, want more than %d: carol's write on the other task is what moves the document between the close's reading of the row and its write, and no reading of the row shows it",
			artifactID, stored, head)
	}
	// The write and the settlement on the other task left task A's record where it was, so the
	// row's facts and the record both read as the parked close read them.
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	if moved := recordCreditSeq(t, taskA, artifactID); moved != creditSeq {
		t.Fatalf("the record of %s stands at credit sequence %d, want %d, the one the close read its source at: the write below would be refused by the record rather than by its snapshot having read no row",
			artifactID, moved, creditSeq)
	}

	close(release)
	waitForRefusedAppendClose(t, taskA)
	requireNoPendingSettlement(t, taskA, artifactID,
		"the close let go once the other task had written and settled, leaving the row reading at the write exactly as the close read it: none")
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
}

// A close the append gate's refusal started must write back no source the record has moved past,
// even where the row it read has not moved at all. The two part company whenever the room
// observes an edit whose append has not landed: the credit names the editor on the record and
// moves its credit sequence there and then, while the document's pending-settlement row is
// written where that edit is stored, later or never (creditContentChange, updateOwedStatement). The
// row then reads at the write exactly as the close read it while the record names somebody
// else, so the credit sequence the source was read at is the one reading that refuses the
// write, and the row's own facts cannot make it (recordClosedAt,
// settlementRowFacts.unchangedSince, persistLastActor).
//
// Here alice types into a writable room on an open issue, alone in it, so her keystroke credits
// her and nobody else and its append writes her to the row (connectedCreditLocked). Bob's name
// then goes on that row as a committed write puts it there, without moving the row's age and
// without touching the record (recordRowEditSource), so the row names bob while the record
// names alice. The issue closes unheard, as a listener's redial leaves it (this test runs no
// room sync), far enough back for the update's age to decide it, and the gate refuses alice's
// next keystroke (ErrIssueClosed): the room credits her for it, which is the record's source
// and its sequence moving once more, and the append stores nothing and leaves the row where it
// was (gateAppend). The close that refusal starts reads bob's row and alice off the record,
// closes the room, and is held where it has that row still to write (parkCloseAfterRoomClosed).
//
// While it is held carol's edit is credited on the record as the room credits an edit it has
// observed whose append has not landed - the record's latest edit source and its credit
// sequence, with no settlement to take that source, this service's Settle being an hour
// (recordRoomEditSource): the record names carol and stands at a credit sequence past the one
// alice was read at, and the row, which no append has written since the close read it, still
// names bob.
//
// The close is then let go and waited for (evictions, waitForRefusedAppendClose). The row must
// still name bob. Nothing about the row refuses this write - it carries the age and the name the
// close read, which the stored head standing still says - so the record is what refuses it, and
// at the credit sequence alone, since the flag reads closed as the close left it. A guard asking
// only for that flag puts alice on the row, naming as the document's latest editor a source the
// record itself has moved past.
//
// The service's settlements are held from the close on (holdSettlementsOnceArmed): alice's socket
// leaving the closed room runs one at once (settleLastPeer), which settles the closed issue's
// document, as it should, and can take the row and clear the record this test reads.
func TestACloseForARefusedAppendWritesNoPendingSettlementRowWhereTheRecordsSourceAloneMoved(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	// Alice's connect makes a durable append of its own that changes no content; it lands before
	// the head is read, so the head stands still unless her keystroke moves it.
	waitForLandedAppends(t, service, artifactID)
	head := storedHead(t, database, artifactID)
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	typeOver(t, alice, "before", "alice typed")
	waitFor(t, roomWait(t), "alice's keystroke on the open issue to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	waitForLandedAppends(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	requirePendingSettlementActor(t, service, artifactID, alicesEdit,
		"alice's keystroke landed on the open issue, the last append to write the row")

	bobsEdit := model.Actor{Kind: "user", ID: "bob"}
	recordRowEditSource(t, service, artifactID, bobsEdit)
	requirePendingSettlementActor(t, service, artifactID, bobsEdit,
		"bob's committed write, which names him on the row and leaves the record alone")
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	landed := storedHead(t, database, artifactID)
	parked, release := parkCloseAfterRoomClosed(service, artifactID)

	holdSettlements()
	// Closed far enough back that the gate judges alice's keystroke by its age alone: inside the
	// margin it stores a browser's update whatever its age (observedBeforeClose).
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "alice typed", "alice typed after the close")
	awaitRefusedAppendCloseParked(t, parked)
	requireEnds(t, alice, "the close the gate's refusal started closed the room and left alice's browser connected")
	// What the parked close holds: alice on a record reading closed, and a row naming bob. A
	// close holding no source writes no row whatever the guard does, and the readings below would
	// hold on their own.
	requireRecordClosed(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	requirePendingSettlementActor(t, service, artifactID, bobsEdit, "the close parked with that row still to write")
	// The row is the reading that cannot refuse the write below, and the head standing where it
	// stood before alice's refused keystroke is what says so: an append is what stamps the row a
	// new age, and none has landed since the close read it.
	if moved := storedHead(t, database, artifactID); moved != landed {
		t.Fatalf("the document moved from update %d to %d while the close waited: an append has written the row, and the write below would be refused by the row's own facts rather than by the credit sequence",
			landed, moved)
	}
	creditSeq := recordCreditSeq(t, service, artifactID)

	carolsEdit := model.Actor{Kind: "user", ID: "carol"}
	recordRoomEditSource(service, artifactID, carolsEdit)
	if moved := recordCreditSeq(t, service, artifactID); moved == creditSeq {
		t.Fatalf("the record of %s still stands at credit sequence %d, the one the parked close read its source at: carol's recorded edit must move it, or there is nothing here for the sequence to refuse",
			artifactID, moved)
	}

	close(release)
	waitForRefusedAppendClose(t, service)
	requirePendingSettlementActor(t, service, artifactID, bobsEdit,
		"the close let go once an edit the record took had moved it past the source that close read")
	requireRecordLastActor(t, service, artifactID, carolsEdit)
	requireRecordClosed(t, service, artifactID)
}

// recordRoomEditSource names actor the latest edit source on artifactID's record and moves the
// record's credit sequence, as the credit of an edit the room has observed whose append has not
// landed does, leaving the document's pending-settlement row to that append, which writes it
// later or never (creditContentChange, updateOwedStatement). recordActor stages the edit that landed,
// which writes the row too.
func recordRoomEditSource(service *Service, artifactID string, actor model.Actor) {
	state := service.lockState(artifactID)
	state.creditSeq.Add(1)
	state.lastActor = new(actor)
	state.unsettled = true
	service.unlockState(artifactID, state)
}

// clearPendingSettlementRow deletes artifactID's pending-settlement row under the document's
// advisory lock, as the transaction of the settlement that covers the document's edits deletes it
// (clearSettlementPending), here one that keeps no editor and so forgets any closed edit source. A
// test stages a document owing no settlement with it, after a staged edit of its own has written
// the row a landed edit leaves (recordActor).
func clearPendingSettlementRow(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin clearing the pending settlement of %s: %v", artifactID, err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock the document to clear the pending settlement of %s: %v", artifactID, err)
	}
	if err := clearSettlementPending(ctx, tx, artifactID, nil); err != nil {
		t.Fatalf("clear the pending settlement of %s: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the cleared pending settlement of %s: %v", artifactID, err)
	}
}

// The close the append gate's refusal starts reads the same two readings in the same order as
// the issue-open lane does, and a settlement committing between them is what that order is for
// there as well: the document's pending-settlement row first, under the room's close gate, and
// the room's record after it (closeRefusedAppendRoom, closeSnapshot). Read the record first and
// such a settlement lands inside the snapshot's reading of the row while the record's reading
// is from before it: the row the close then holds is as new as the one its write re-reads under
// the document's advisory lock, so the row's facts agree, and the record answers for nothing a
// settlement on another task does - it moves neither this record's closed flag nor its credit
// sequence - so the write commits a source the document has moved past
// (settlementRowFacts.unchangedSince, recordClosedAt, persistLastActor).
//
// A settlement alone cannot tell the two orders apart, since a close whose snapshot read no row
// writes nothing whatever its record says (persistLastActor). What the record-first order lets
// through is a row written again after that settlement: both of that order's readings hold it
// and neither of this one's does. So the gap staged here holds the settlement and then the edit
// it did not cover.
//
// Here alice types into a writable room on task A, alone in it, so her keystroke credits her and
// nobody else and its append writes her to the row (connectedCreditLocked), with no settlement
// to take either, this service's Settle being an hour. The issue then closes unheard, as a
// listener's redial leaves it (neither task here runs a room sync), far enough back for the
// update's age to decide it, and the gate refuses her next keystroke (ErrIssueClosed): the room
// credits her for it too, and the append stores nothing (gateAppend). The close that refusal
// starts is parked between its two readings (parkCloseBetweenItsSnapshotReads), where it holds
// the room's close gate, no lock of the record and no transaction, so the work below commits as
// it would have had nothing parked it.
//
// While it is parked the issue reopens in the database, unheard here, and task B, a second
// Dispatch process on the same database, settles the document - crediting the edits the row
// stood for with a version and taking the row (clearSettlementPending) - and carol then writes
// through task B, the edit that settlement did not cover, whose commit leaves the document owing
// again on a row naming her. Task A hears none of it, so the record its close goes on to read
// reads exactly as it did before the settlement, at the credit sequence alice's refused keystroke
// left it at: the record half of the write's guard passes, and the row's facts are what refuse
// it.
//
// The close is then let go and waited for (evictions, waitForRefusedAppendClose). The row must
// still name carol: the close read a row naming alice and the write re-reads carol's, which
// carries an age no reading before it holds (updateOwedStatement). A write made the other way
// puts alice there, owing a settlement for an edit task B's version has already credited her
// with, on a document carol edited last. The record keeps alice and reads closed, as a refused
// write leaves both, since clearing is what a written row buys (persistClosedLastActor,
// lastActorPersisted).
//
// Task A's settlements are held from the close on (holdSettlementsOnceArmed): alice's socket
// leaving the closed room runs one at once (settleLastPeer), which settles the closed issue's
// document, as it should, and can take carol's row and clear the record this test reads.
func TestTheAppendGatesCloseWritesNoPendingSettlementRowASettlementTookInsideItsSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, serverA := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, taskA)
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	// Alice's connect makes a durable append of its own that changes no content; it lands before
	// the head is read, so the head stands still unless her keystroke moves it.
	waitForLandedAppends(t, taskA, artifactID)
	head := storedHead(t, database, artifactID)
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	typeOver(t, alice, "before", "alice typed")
	waitFor(t, roomWait(t), "alice's keystroke on the open issue to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	waitForLandedAppends(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	requirePendingSettlementActor(t, taskA, artifactID, alicesEdit,
		"alice's keystroke landed on the open issue, the row the close reads at its snapshot")

	taskB, _ := newTestServiceInstance(t, database)
	carolsEdit := model.Actor{Kind: "user", ID: "carol"}
	parked, release := parkCloseBetweenItsSnapshotReads(taskA, artifactID)

	holdSettlements()
	// Closed far enough back that the gate judges alice's next keystroke by its age alone: inside
	// the margin it stores a browser's update whatever its age (observedBeforeClose).
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "alice typed", "alice typed after the close")
	awaitCloseParked(t, parked)
	// The credit sequence the close reads its source at, once it is past the gap. Nothing below
	// moves it, so the record half of the guard passes at the write and the row's facts are what
	// refuse it (recordClosedAt).
	creditSeq := recordCreditSeq(t, taskA, artifactID)

	// The issue reopens first, for carol's write below: a closed issue refuses a person's write
	// (ErrIssueClosed), and settleTheDocumentNow's load too, which carries no owner-verified mark
	// (warmLiveDocument, allowInject). Task A hears neither that nor anything below it.
	writeIssueClosed(t, database, "DOC-1", false)
	settleTheDocumentNow(t, taskB, artifactID)
	requireNoPendingSettlement(t, taskB, artifactID, "the settlement on the other task, which took the row the close had read")
	writeThroughLedger(t, taskB, artifactID, carolsEdit, "Carol typed on the other task.\n", withoutVersion)
	requirePendingSettlementActor(t, taskB, artifactID, carolsEdit,
		"carol's write on the other task, the edit its settlement did not cover")
	// The settlement and the write on the other task left task A's record where it was, so the
	// record the close reads below is the one it would have read before either of them.
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	if moved := recordCreditSeq(t, taskA, artifactID); moved != creditSeq {
		t.Fatalf("the record of %s stands at credit sequence %d, want %d, the one the close reads its source at: the write below would be refused by the record rather than by the row",
			artifactID, moved, creditSeq)
	}

	close(release)
	requireEnds(t, alice, "the close the gate's refusal started left alice's browser connected")
	waitForRefusedAppendClose(t, taskA)
	requirePendingSettlementActor(t, taskA, artifactID, carolsEdit,
		"the close let go once a settlement on the other task had taken the row it read and the edit after it had written another")
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
}

// parkCloseAfterRoomClosed makes service park the first close of artifactID's room that closed
// it, where ygo's CloseRoom has returned and the close has the record's latest edit source still
// to write to the document's pending-settlement row (closeRefusedAppendRoom,
// persistClosedLastActor): the room server runs afterClose there, holding the room's close gate
// (roomServer.closeHeld). It answers the channel the hook closes once that close is parked
// (awaitRefusedAppendCloseParked) and the one the test closes to let it go. The hook the service
// installed, the test hooks' close count, runs on every close as it did (New).
//
// afterClose is documented as a hook that must not block, and this one blocks: nothing waits
// behind the gate it holds here, since a repair that finds the gate held writes nothing and
// returns rather than waiting (roomServer.holdOpen), neither a browser's load nor its keystroke
// takes that gate, and no other close of the room is made. A close after the first runs
// unparked, as does every close of another room: the staging holds one close, and a second
// waiting on a channel the test never closes would be a close that never returns.
func parkCloseAfterRoomClosed(service *Service, artifactID string) (parked chan struct{}, release chan struct{}) {
	parked, release = make(chan struct{}), make(chan struct{})
	counted := service.srv.afterClose
	var first atomic.Bool
	service.srv.afterClose = func(room string) {
		if counted != nil {
			counted(room)
		}
		if room != artifactID || !first.CompareAndSwap(false, true) {
			return
		}
		close(parked)
		<-release
	}
	return parked, release
}

// holdSettlementsOnceArmed makes service hold every settlement that starts after the returned arm
// is called, as it starts (beforeSettleStart), until the test ends. A test that reads what a close
// left - the document's pending-settlement row, the record's latest edit source - arms it before
// the close: a closed issue's document settles as an open issue's does, and a room's last browser
// leaving runs the settlement at once (settleLastPeer), so one could take the row and clear the
// record before the test reads them. The hook is set as service is made, before it settles
// anything, since a settlement reads it unlocked, and the hold lets go before the cleanups
// registered ahead of it shut service down.
func holdSettlementsOnceArmed(t *testing.T, service *Service) (arm func()) {
	t.Helper()
	var armed atomic.Bool
	release := make(chan struct{})
	testcleanup.Add(t, func() { close(release) })
	service.settleSeams.beforeSettleStart = func(string) {
		if armed.Load() {
			<-release
		}
	}
	return func() { armed.Store(true) }
}

// recordLastActor is the latest edit source service's record of artifactID's room holds, nil
// where it holds none or the service holds no record of the room. It is that reading for a wait,
// where requireRecordLastActor is the same reading as an assertion.
func recordLastActor(service *Service, artifactID string) *model.Actor {
	state := service.lockExistingState(artifactID)
	if state == nil {
		return nil
	}
	lastActor := state.lastActor
	service.unlockState(artifactID, state)
	return lastActor
}

// recordCreditSeq is the credit sequence service's record of artifactID's room stands at, the
// sequence a close reads its latest edit source at and the one its write of that source to the
// document's pending-settlement row is refused at where an edit has moved it since
// (closeRecordLocked, recordClosedAt).
func recordCreditSeq(t *testing.T, service *Service, artifactID string) uint64 {
	t.Helper()
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatalf("the service holds no record of %s's room, so it stands at no credit sequence", artifactID)
	}
	creditSeq := state.creditSeq.Load()
	service.unlockState(artifactID, state)
	return creditSeq
}

// closeIssueBehindAParkedClose closes issueKey in the database and hands service the notification
// that commit sends, on a goroutine of its own, for a test holding a close parked where it has
// closed artifactID's room (parkCloseAfterRoomClosed). The close the notification makes writes the
// record and the document's pending-settlement row first and closes the room last, and that close
// waits for the room's close gate, which the parked close holds until the test lets it go
// (setRoomIssueOpen, closeWhenFree): the goroutine is what keeps the test from waiting there with
// it. It waits for the record to read closed, the first of that close's writes, and answers the
// channel the goroutine closes once the notification has been dealt with (awaitNotifiedClose).
func closeIssueBehindAParkedClose(t *testing.T, service *Service, issueKey, artifactID string) chan struct{} {
	t.Helper()
	writeIssueClosed(t, service.store, issueKey, true)
	handled := make(chan struct{})
	go func() {
		defer close(handled)
		service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), issueKey)
	}()
	waitFor(t, roomWait(t), "the notified close of "+issueKey+" to mark the record of "+artifactID+" closed", func() bool {
		return recordReadsClosed(service, artifactID)
	})
	return handled
}

// recordReadsClosed is whether service's record of artifactID's room reads its issue closed,
// false where the service holds no record of it. It is that reading for a wait, where
// requireRecordClosed is the same reading as an assertion, through the pair the service reads it
// with (lockExistingState, unlockState).
func recordReadsClosed(service *Service, artifactID string) bool {
	state := service.lockExistingState(artifactID)
	if state == nil {
		return false
	}
	closed := state.closed
	service.unlockState(artifactID, state)
	return closed
}
