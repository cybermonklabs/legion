package docs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// INFRA-9179 R1, R2 (the decision is recorded on LINUX-3245): a page's frame whose apply leaves
// part of it past the document's store - a guarded insert whose predecessor the room lacks, or a
// deletion of a struct the room lacks, parked in the ordinary pending queue - is answered 0
// (Server.AnswerParkedNotApplied), so the page keeps its row: a landing can still refuse the
// guarded part, and a 1 would delete a row whose edit the room has not applied. Once the part
// lands, the room asks the page for its state again (Server.ResyncPeer) with no reconnect, and
// answers the page's SyncStep2 1 once the store holds it all: that 1 is the receipt the page
// deletes its rows on (pending-sync.ts, clearThrough). A refused part gets the refusal instead, and
// a part never judged leaves the frame answered 0 while the socket goes on. Each page here is a
// statusFramePage, which holds its own edits in its copy of the document and answers the room's
// SyncStep1 with a SyncStep2 at once, as a browser's provider does.

// resyncWait bounds a row's wait for the room's resync, so a room that never asks the page again
// fails the row rather than hold it until the binary's deadline.
const resyncWait = 20 * time.Second

// readUntilWithin reads the room's messages as readOne does until done holds or the socket ends,
// and reports whether done held within limit.
func (s *statusFramePage) readUntilWithin(limit time.Duration, done func() bool) bool {
	s.t.Helper()
	end := time.Now().Add(limit)
	for !done() {
		if s.ended != nil || !s.readOneBefore(end) {
			return done()
		}
	}
	return true
}

// sendOwnEdit applies update to the page's copy of the document, as the page holds its own edits,
// and sends it to the room.
func (s *statusFramePage) sendOwnEdit(update []byte) {
	s.t.Helper()
	if err := crdt.ApplyUpdateV1(s.doc, update, nil); err != nil {
		s.t.Fatalf("apply the page's own edit to its copy of the document: %v", err)
	}
	s.sendSync(ygsync.EncodeUpdate(update))
}

// awaitAnsweredZero reads until the page holds the SyncStatus of its frame sent as the index-th
// answered one (from 0), and fails the test unless the room answered it 0.
func (s *statusFramePage) awaitAnsweredZero(index int, frame string) {
	s.t.Helper()
	s.readUntil(frame+"'s answer", func() bool { return len(s.statuses) > index })
	if s.statuses[index] != 0 {
		s.t.Fatalf("%s was answered %d (statuses %v), want 0: the page deletes its row on a 1, and the room has not applied all of it", frame, s.statuses[index], s.statuses)
	}
}

// requireResyncedTo1 reads until the room has asked the page for its state again after the
// answer of its index-th frame, and the page's SyncStep2 in answer is answered, and fails the test
// unless that SyncStep2 was answered 1 with the socket open throughout: no reconnect.
func (s *statusFramePage) requireResyncedTo1(index int, why string) {
	s.t.Helper()
	resynced := func() bool { return len(s.step1At) > 1 && len(s.statuses) > index+1 }
	if !s.readUntilWithin(resyncWait, resynced) {
		s.t.Fatalf("the room did not ask the page for its state again within %s after %s (SyncStep1 after %v answers, statuses %v, socket end %v)", resyncWait, why, s.step1At, s.statuses, s.ended)
	}
	if at := s.step1At[len(s.step1At)-1]; at != index+1 {
		s.t.Fatalf("the room's resync came after %d answers, want after the frame's own answer (%d)", at, index+1)
	}
	if s.statuses[index+1] != 1 {
		s.t.Fatalf("the page's SyncStep2 in answer to the resync was answered %d (statuses %v), want 1", s.statuses[index+1], s.statuses)
	}
	if s.ended != nil {
		s.t.Fatalf("the page's socket ended (%v): the resync's receipt is due without a reconnect", s.ended)
	}
}

// The rows differ in what lands U: P from another page, P from another process's append that a
// catch-up applies, and P from another page after the page reconnected, whose SyncStep2 carries U
// while U waits unjudged. That SyncStep2's apply commits nothing, so it is decided at its end rather
// than at its own commit (parked_resync.go, endFrame).
func TestAGuardedInsertLaterAppliedIsAnsweredZeroThenTheResyncsOne(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"page", "catch-up", "page after a reconnect"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			s, room, a, b, f, _ := openGuardedPageRoom(t, false)
			a.sendOwnEdit(f.update)
			a.awaitAnsweredZero(1, "U, whose predecessor the room lacks")
			if s.srv.GetDoc(room).PendingStats().Guarded == 0 {
				t.Fatal("the room answered U and guards none of it, so nothing here is tested")
			}
			if guardedMarkerCount(t, s.store, room) == 0 {
				t.Fatal("U was answered with no durable marker of its guarded part")
			}
			resynced, frame := a, 1
			if source == "page after a reconnect" {
				// The page's next connection holds U, which its SyncStep2 carries again.
				next := dialStatusFramePage(t, a.serverURL, room, writableStatusFramePage())
				if err := crdt.ApplyUpdateV1(next.doc, f.update, nil); err != nil {
					t.Fatal(err)
				}
				_ = a.connection.Close()
				next.answerToken()
				next.handshake()
				next.awaitAnsweredZero(0, "the reconnect's SyncStep2, which carries U unjudged")
				resynced, frame = next, 0
			}
			switch source {
			case "page", "page after a reconnect":
				b.sendSync(ygsync.EncodeUpdate(f.predecessor))
				b.readUntil("P's answer", func() bool { return len(b.statuses) == 2 })
				if b.statuses[1] != 1 {
					t.Fatalf("P was answered %v, want 1", b.statuses)
				}
			case "catch-up":
				appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, s.store)), room, f.predecessor)
				if _, err := s.catchUpRoom(context.Background(), s.store.Pool, room, s.srv.GetDoc(room)); err != nil {
					t.Fatal(err)
				}
			}
			resynced.requireResyncedTo1(frame, "P's landing of U")
			// The 1 deletes the page's row of U, so doc_updates holds U as landed by then: the
			// landing's append moved U out of its guarded row and deleted its marker.
			if markers := guardedMarkerCount(t, s.store, room); markers != 0 {
				t.Fatalf("the page's state was answered 1 while doc_updates still marks %d guarded ranges: U's landing was not stored", markers)
			}
			waitForLandedAppends(t, s, room)
			loaded, err := s.persistence.Load(context.Background(), room)
			if err != nil {
				t.Fatal(err)
			}
			requireGuardedRead(t, loaded.Update, true)
		})
	}
}

func TestAGuardedInsertLaterRefusedGetsTheRefusalAndNoOne(t *testing.T) {
	t.Parallel()
	s, room, a, b, f, _ := openGuardedPageRoom(t, true)
	refused := make(chan error, 1)
	s.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { refused <- err }
	a.sendOwnEdit(f.update)
	a.awaitAnsweredZero(1, "U, whose predecessor the room lacks")
	b.sendSync(ygsync.EncodeUpdate(f.predecessor))
	b.readUntil("P's answer", func() bool { return len(b.statuses) == 2 })
	if b.statuses[1] != 1 {
		t.Fatalf("P was answered %v, want 1", b.statuses)
	}
	if err := testwait.Receive(t, "the landing's durable refusal of U", refused); err != nil {
		t.Fatal(err)
	}
	// The room asks the page for its state, which carries U again, and refuses it at once with
	// the refusal message: the page keeps U's row as work it cannot send, and no 1 deletes it.
	if !a.readUntilEndWithin(resyncWait) {
		t.Fatalf("the page's socket was still open %s after the refusal (statuses %v, SyncStep1 after %v answers)", resyncWait, a.statuses, a.step1At)
	}
	requireRefusedUpdateClose(t, a, 1)
	requireRefusalMessage(t, a, f.client, f.clock)
	if slices.Contains(a.statuses[1:], 1) {
		t.Fatalf("the page was answered 1 after its handshake (statuses %v): it deletes a row of U, which Postgres never holds", a.statuses)
	}
	waitForLandedAppends(t, s, room)
	for _, row := range storedRows(t, s.store, room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
	requirePageStillOpen(t, b)
}

func TestAGuardedInsertNeverJudgedIsAnsweredZeroAndItsSocketGoesOn(t *testing.T) {
	t.Parallel()
	s, room, a, b, f, _ := openGuardedPageRoom(t, false)
	a.sendOwnEdit(f.update)
	a.awaitAnsweredZero(1, "U, whose predecessor the room lacks")
	updates := a.updates
	b.sendSync(ygsync.EncodeUpdate(docspeer.Transact(b.doc, typeParagraph(b.doc, "Another page's edit."))))
	b.readUntil("the other page's answer", func() bool { return len(b.statuses) == 2 })
	if b.statuses[1] != 1 {
		t.Fatalf("the other page's edit was answered %v, want 1", b.statuses)
	}
	if !a.readUntilWithin(resyncWait, func() bool { return a.updates > updates }) {
		t.Fatalf("the page with U unjudged did not receive the other page's edit within %s (socket end %v)", resyncWait, a.ended)
	}
	if failure := s.liveInstance(room).deliveryFailure(); failure != nil {
		t.Fatalf("the room instance failed while U waits unjudged: %v", failure)
	}
	// The page's later frame is answered at once, and its 1 deletes only its own row
	// (pending-sync.ts, clearUpdate), so U's row stays. Nothing lands U, so the room asks the page
	// for nothing: a resync the other page's commit started would come before that answer, and the
	// page would answer it with a SyncStep2 carrying U, answered 0.
	requirePageStillOpen(t, a)
	if !slices.Equal(a.statuses, []uint64{1, 0, 1}) || len(a.step1At) != 1 {
		t.Fatalf("the page read the SyncStatus flags %v and the room's SyncStep1 after %v answers, want [1 0 1] and only the handshake's", a.statuses, a.step1At)
	}
}

func TestAParkedDeletionWhoseStructArrivesIsAnsweredZeroThenTheResyncsOne(t *testing.T) {
	t.Parallel()
	s, room, a, b, _, _ := openGuardedPageRoom(t, false)
	fragment := a.doc.GetXmlFragment(fragmentName)
	inserted := docspeer.Transact(a.doc, typeParagraph(a.doc, "A paragraph the room receives late."))
	deletion := docspeer.Transact(a.doc, func(txn *crdt.Transaction) { fragment.Delete(txn, 0, 1) })
	// The page's deletion reaches the room before the paragraph it deletes, which reaches it from
	// another socket: a judged apply guards inserts only, so the deletion waits in the ordinary
	// pending queue.
	a.sendSync(ygsync.EncodeUpdate(deletion))
	a.awaitAnsweredZero(1, "the deletion of a paragraph the room lacks")
	if pending := s.srv.GetDoc(room).PendingStats(); pending.DeleteRanges == 0 || pending.Guarded != 0 {
		t.Fatalf("the room parks %+v, want the deletion parked as ordinary bytes, so nothing here is tested", pending)
	}
	b.sendSync(ygsync.EncodeUpdate(inserted))
	b.readUntil("the paragraph's answer", func() bool { return len(b.statuses) == 2 })
	if b.statuses[1] != 1 {
		t.Fatalf("the paragraph was answered %v, want 1", b.statuses)
	}
	a.requireResyncedTo1(1, "the paragraph's arrival, whose drain applied the deletion")
	if pending := s.srv.GetDoc(room).PendingStats(); pending.DeleteRanges != 0 {
		t.Fatalf("the room still parks %+v once the paragraph arrived", pending)
	}
	if got := currentLiveMarkdown(t, s, room); strings.Contains(got, "A paragraph the room receives late.") {
		t.Fatalf("the room shows the deleted paragraph: %q", got)
	}
}
