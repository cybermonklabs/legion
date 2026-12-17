package docs

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A browser's update that the room drops gets no SyncStatus of 1, and its socket is closed with
// 4412. ygo may answer such an update 0 (Server.AnswerOnceStored), but the store hold keeps every
// SyncStatus of a failed room instance back and the 4412 close drops it unsent (send_hold.go,
// "The receipt"), so the page learns of the drop from the close and keeps its saved row. Each drop
// of the rule closes the room: a failed room and a failed append through the failed room's
// eviction (failRoom, evictFailed), and a closed issue's refusal and cut through the close of the
// refused room instance (refuseClosedIssueAppend, closeRefusedAppendRoom). Here each row holds the
// close where it starts (beforeFailedEviction, beforeRefusedAppendClose), and a page's socket reads
// the SyncStatus (Hocuspocus message type 8) and Pong messages it gets: an update of a room that
// has failed, a run a closed issue refuses whole, an update past a closed issue's cut, and an
// update whose append failed. The page sends its token as the dashboard's provider does as its
// socket opens, since a socket joins its room read-only and the answer to its token makes it
// writable (Service.authorizeSchemaVersion). The room answers the page's probe 1 first, so the
// socket is writable and the hold's to keep a 1. Each row then checks that a Ping is answered with
// no SyncStatus of 1 before it, that no stored update carries the dropped edit, that the drop
// started the close the row expects, and lets that close go on, which closes the page's socket
// with 4412 before any SyncStatus of 1.
func TestADroppedUpdateGetsNoReceiptAndItsSocketIsClosedWith4412(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// failed is whether the drop fails the room, so the close it starts is the failed room's
		// eviction; otherwise it is the close for the room's closed issue.
		failed bool
		drop   func(t *testing.T, r *droppedAnswerRoom)
	}{
		{name: "room-failed", failed: true, drop: func(t *testing.T, r *droppedAnswerRoom) {
			// The room fails before the edit, and its eviction waits, so the room still takes the
			// edit, and its call finds the room failed and drops it (dropUpdate).
			r.service.failRoom(r.artifactID, errors.New("test: fail the room before the page's edit"))
			r.requireDropped(t, "An edit of a room that has failed.")
		}},
		{name: "issue-closed-refuses-the-run-whole", drop: func(t *testing.T, r *droppedAnswerRoom) {
			// The issue closed longer ago than closeMargin before the edit, and no room sync runs
			// here, so nothing tells the room: the gate refuses the run of the edit whole
			// (ErrIssueClosed).
			writeIssueClosedAgo(t, r.database, "DOC-1", closeMargin+30*time.Second)
			r.requireDropped(t, "An edit made after the close.")
		}},
		{name: "past-the-close-cut", drop: func(t *testing.T, r *droppedAnswerRoom) {
			// One keystroke the room takes while the close is within closeMargin and one it takes
			// after the margin is out, both queued behind the room's held appends, as
			// queueAKeystrokeEachSideOfTheClose arranges them for a browser's peer: the first
			// one's batch runs through the second, stores the first and cuts the second
			// (RoomFlush.cut), whose own call then has it refused.
			const inTime, afterTheClose = "typed in time", "typed after the close"
			if err := r.service.HoldRoomPersistence(r.artifactID, 3*closeMargin); err != nil {
				t.Fatalf("hold the room's appends: %v", err)
			}
			writeIssueClosed(t, r.database, "DOC-1", true)
			sendUpdate(t, r.page, r.artifactID, typedParagraph(t, inTime))
			waitPastCloseMargin(t, r.database, "DOC-1")
			// Half a margin past the margin: the gate judges the second keystroke's age on this
			// process's clock against the close on the database's, so the two need only run at
			// about the same rate.
			time.Sleep(closeMargin / 2)
			sendUpdate(t, r.page, r.artifactID, typedParagraph(t, afterTheClose))
			var queued []*queuedClass
			waitFor(t, roomWait(t), "both keystrokes to be queued on the room", func() bool {
				state := r.service.lockExistingState(r.artifactID)
				if state == nil {
					return false
				}
				defer r.service.unlockState(r.artifactID, state)
				queued = slices.Clone(state.updateClasses)
				return len(queued) == 2
			})
			if through, _, _ := r.service.roomBatchThrough(r.artifactID, queued[0], false); through != queued[1].seq {
				t.Fatalf("the batch of the first keystroke runs through position %d, not the second keystroke's %d: the two are not one run the close cuts", through, queued[1].seq)
			}
			// The room took both before the first one's store, so the first one's SyncStatus waits
			// for the second one's store too, which the gate refuses: neither is answered 1
			// (requireTheClose). The refusal's close starts once the first one's batch committed.
			testwait.Receive(t, "the close for the room's closed issue to start", r.refusing)
			if !historyCarries(storedHistory(t, r.service.store, r.artifactID), inTime) {
				t.Fatal("no stored update carries the keystroke the room took in time")
			}
			r.requireUnstored(t, afterTheClose)
		}},
		{name: "append-failed", failed: true, drop: func(t *testing.T, r *droppedAnswerRoom) {
			// The edit's own batch fails at its commit, which fails the room (appendFailed).
			failDocumentCommits(t, r.database, r.artifactID)
			r.requireDropped(t, "An edit whose append fails.")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newDroppedAnswerRoom(t)
			row.drop(t, r)
			r.requireTheClose(t, row.failed)
		})
	}
}

// droppedAnswerRoom is one row's room: a document on an open issue with its seeded text stored,
// served over HTTP by a service of its own on a database of its own whose room appends a test can
// hold (newHeldAppendsService), and a writable page's socket to its room, which has answered the
// page's token and probe. The room's close waits where each drop starts it - the failed room's
// eviction (beforeFailedEviction), the close for the room's closed issue
// (beforeRefusedAppendClose) - until the row lets it go.
type droppedAnswerRoom struct {
	service    *Service
	database   *store.Store
	artifactID string
	page       *gws.Conn
	// answers is what the page's socket received after its probe's answer.
	answers *answerWatch
	// evicting and refusing are closed once the failed room's eviction, or the close for the
	// room's closed issue, has started and waits.
	evicting, refusing chan struct{}
	// release lets each held close go on. It runs at the latest as the row's cleanups begin, before
	// the server's close and the service's shutdown, which waits for the closes it holds.
	release func()
}

// newDroppedAnswerRoom builds a row's room, holds its closes, has its page's token answered
// read-write and its probe answered 1 and stored, so every update of the room before the row's
// own has landed.
func newDroppedAnswerRoom(t *testing.T) *droppedAnswerRoom {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	r := &droppedAnswerRoom{
		service:    service,
		database:   database,
		artifactID: artifactID,
		evicting:   make(chan struct{}),
		refusing:   make(chan struct{}),
	}
	let := make(chan struct{})
	var released, evicted, refused sync.Once
	r.release = func() { released.Do(func() { close(let) }) }
	testcleanup.Add(t, r.release)
	service.beforeFailedEviction = func(room string) {
		if room == artifactID {
			evicted.Do(func() { close(r.evicting) })
			<-let
		}
	}
	service.beforeRefusedAppendClose = func(room string) {
		if room == artifactID {
			refused.Do(func() { close(r.refusing) })
			<-let
		}
	}
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	r.page = mustDialPage(t, server.URL, artifactID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()))
	if !tokenWritable(t, r.page, artifactID, strconv.Itoa(pmdoc.SchemaVersion())) {
		t.Fatal("the room answered the page's token read-only")
	}
	if !probeWritable(t, r.page, artifactID) {
		t.Fatal("the room answered the page's probe 0: the page's socket is read-only, so a 0 for its edit would not be the drop's")
	}
	waitForLandedAppends(t, service, artifactID)
	r.answers = watchAnswers(r.page)
	return r
}

// requireDropped sends the page's edit typing text and fails the test where the room answers it 1
// before it answers the page's Ping, or a stored update carries it.
func (r *droppedAnswerRoom) requireDropped(t *testing.T, text string) {
	t.Helper()
	sendUpdate(t, r.page, r.artifactID, typedParagraph(t, text))
	r.answers.pingAnsweredFirst(t, r.page, r.artifactID, "the page's Ping is answered after its dropped edit",
		fmt.Sprintf("no SyncStatus 1: the room answered the dropped edit %q 1", text))
	r.requireUnstored(t, text)
}

// requireUnstored fails the test when a stored update of the room's document carries text.
func (r *droppedAnswerRoom) requireUnstored(t *testing.T, text string) {
	t.Helper()
	if historyCarries(storedHistory(t, r.service.store, r.artifactID), text) {
		t.Fatalf("a stored update carries the edit %q, which the room dropped", text)
	}
}

// requireTheClose waits for the close the row expects to start - the failed room's eviction
// where failed is set, the close for the room's closed issue otherwise - and fails the test where
// the other started too. It then lets the close go on, and fails the test unless the server closes
// the page's socket with 4412 having sent it no SyncStatus of 1.
func (r *droppedAnswerRoom) requireTheClose(t *testing.T, failed bool) {
	t.Helper()
	started, other, what := r.refusing, r.evicting, "the close for the room's closed issue"
	if failed {
		started, other, what = r.evicting, r.refusing, "the failed room's eviction"
	}
	testwait.Receive(t, what+" to start", started)
	select {
	case <-other:
		t.Errorf("both the failed room's eviction and the close for the room's closed issue started, want only %s", what)
	default:
	}
	r.release()
	r.answers.requireClosedWithNoReceipt(t, "the page's socket", contracts.DocumentAdmissionRevokedCloseCode)
}
