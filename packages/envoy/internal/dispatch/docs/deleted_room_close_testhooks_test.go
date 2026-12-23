//go:build testhooks

package docs

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// outlivedRoom is a room that stays open across the delete of its document: a browser of issue
// DOC-1's document holds it when the delete commits, the delete's closes have not run, and the
// browser types a keystroke the room's persistence holds before it appends it
// (HoldRoomPersistence), so the keystroke is in the room's queue when a restore commits. The
// room's instance was loaded before the delete, so the document's count of deletes is above the
// one it recorded (roomCursor.deletes), and the gate refuses every run of it whatever the
// document's mark reads.
type outlivedRoom struct {
	database   *store.Store
	service    *Service
	serverURL  string
	artifactID string
	// alice is the browser that holds the room and typed the keystroke the delete had not seen
	// stored; instance is the room instance she types into.
	alice    *docstest.Peer
	instance *roomInstance
	// text is the document's stored text when the delete committed.
	text string
	// begun is closed once the close the gate's refusal of the instance starts has begun
	// (beforeRefusedAppendClose).
	begun <-chan struct{}
}

// outlivedRoomHold is how long the room's appends are held: long enough for a restore to commit
// while alice's keystroke waits, which the rows check once it has.
const outlivedRoomHold = 3 * time.Second

// requireHeldAcrossTheRestore fails unless alice's keystroke is still held in the room's
// persistence, so a restore the row committed before this call was committed while the keystroke
// waited for its append.
func (r outlivedRoom) requireHeldAcrossTheRestore(t *testing.T) {
	t.Helper()
	if !r.service.hasDurableAppend(r.artifactID) {
		t.Fatalf("alice's held append finished before the restore committed, so the restore met no queued keystroke and nothing here is tested")
	}
}

// requireNothingStored waits for the room's held append to reach the gate and fails unless
// nothing alice typed is stored, in an update or in the document's text, then waits for the close
// the refusal starts to have run and fails unless the instance she typed into is closed, her
// socket is ended, and a browser that opens the document next loads the stored text.
func (r outlivedRoom) requireNothingStored(t *testing.T) {
	t.Helper()
	waitForLandedAppends(t, r.service, r.artifactID)
	if rows := storedRowsOf(t, r.database, r.artifactID, r.alice.Doc.ClientID()); rows != 0 {
		t.Fatalf("%d stored updates of %s hold what alice typed into a room that was open when the document was deleted, after the restore had committed", rows, r.artifactID)
	}
	testwait.Receive(t, "the close of the room that outlived the delete to begin", r.begun)
	waitForRefusedAppendClose(t, r.service)
	stored := storedMarkdown(t, r.database, r.artifactID)
	if strings.Contains(stored, refusedKeystrokeText) {
		t.Fatalf("the store renders %q, which holds the keystroke alice typed into a room that was open when the document was deleted", stored)
	}
	if !r.instance.deleteCloseStarted.Load() {
		t.Fatalf("the room instance that outlived the delete took no mark of the delete's refusal, so it started no close")
	}
	if r.service.instanceOf(r.service.srv.GetDoc(r.artifactID)) == r.instance {
		t.Fatalf("the room of %s still holds the instance that was open when the document was deleted: it serves an edit its stored history does not hold", r.artifactID)
	}
	requireEnds(t, r.alice, "the close of the room that outlived the delete left alice's browser on the room that took her keystroke")
	connectWithScope(t, r.serverURL, r.artifactID, "bob", "read-write", stored)
}

// openRoomAcrossDelete opens a document of issue DOC-1 in alice's browser, commits the delete
// with none of its closes (markDocumentDeleted), holds the room's persistence and has alice type
// over the document's first paragraph, and returns once her keystroke is handed to the room's
// persistence and held there.
func openRoomAcrossDelete(t *testing.T) outlivedRoom {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	service.hooks = newTestHooks(TestHooks{Enabled: true})
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	text := storedMarkdown(t, database, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", text)
	instance := service.instanceOf(service.srv.GetDoc(artifactID))
	if instance == nil {
		t.Fatalf("the service lists no instance for the room of %s alice is in", artifactID)
	}
	begun := make(chan struct{})
	var begin sync.Once
	service.beforeRefusedAppendClose = func(room string) {
		if room == artifactID {
			begin.Do(func() { close(begun) })
		}
	}

	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := service.HoldRoomPersistence(artifactID, outlivedRoomHold); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	typeOver(t, alice, "before", refusedKeystrokeText)
	testwait.Until(t, "alice's keystroke to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
	return outlivedRoom{database: database, service: service, serverURL: server.URL, artifactID: artifactID,
		alice: alice, instance: instance, text: text, begun: begun}
}

// A room instance that is open when its document is deleted stores nothing after the delete,
// whether or not the room has been closed for it by the time the document is restored. The room
// is closed after the delete commits, by the process that deleted the document once it has
// committed and by every process on the delete's announcement, and each close reads the mark
// again, so a restore that commits first leaves the room open (deleteCloses). Such a room can hold
// a keystroke its persistence has not appended yet, and the restore clears the mark the gate
// refuses it by: without a record of the delete the room's append, which reaches the gate after
// the restore committed, finds a live document and stores the keystroke a person typed into the
// document while it was deleted. Here alice's keystroke is held in the room's persistence
// (openRoomAcrossDelete), the restore commits, and the hold passes: nothing she typed is stored,
// and the instance closes, as it does when the gate refuses its append for the mark.
func TestARoomOpenAcrossADeleteStoresNothingAfterTheRestoreCommits(t *testing.T) {
	t.Parallel()
	room := openRoomAcrossDelete(t)
	if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
		t.Fatal(err)
	}
	room.requireHeldAcrossTheRestore(t)

	room.requireNothingStored(t)
}

// parkRefusal opens a document of issue DOC-1 in alice's browser, commits refusal's refuse and
// types over the document's text there: the room takes the keystroke, and the gate refuses its
// append, so the room holds an edit its stored history does not. The close that refusal starts
// (refuseDeletedDocumentAppend, refuseClosedIssueAppend) is parked before it runs
// (parkRefusedAppendClose) until the test calls let, which a cleanup calls too, registered after
// the service's shutdown and so run before it, so a row that fails while the close is parked
// leaves no shutdown waiting on it. The service runs the test hooks, so a row can hold its room's
// appends (HoldRoomPersistence).
func parkRefusal(t *testing.T, refusal stateRefusal) parkedRefusal {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	service.hooks = newTestHooks(TestHooks{Enabled: true})
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	refused := service.instanceOf(service.srv.GetDoc(artifactID))
	if refused == nil {
		t.Fatalf("the service lists no instance for the room of %s alice is in", artifactID)
	}
	parked, release := parkRefusedAppendClose(service)
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)

	refusal.refuse(t, database, artifactID)
	typeOver(t, alice, "before", refusedKeystrokeText)
	awaitRefusedAppendCloseParked(t, parked)
	if !refusal.started(refused).Load() {
		t.Fatalf("the close that parked is not the refusal's of %s: the instance alice typed into took no mark of it", refusal.name)
	}
	return parkedRefusal{refusal: refusal, database: database, service: service, serverURL: server.URL,
		artifactID: artifactID, alice: alice, refused: refused, let: let, begun: parked}
}

// The close a refused append starts for the delete can run after the document's restore has
// committed, and it closes the room whose append was refused all the same. ygo applied alice's
// keystroke to that room in memory and the append stored none of it, so the room holds an edit
// the store does not: left open, it hands the edit to every browser that syncs from it, while a
// process that loads the document from the store never sees it. Here the close parks before it
// runs (beforeRefusedAppendClose), the restore commits, and the close is let go: the instance
// whose append was refused must be gone and alice's socket ended, and bob's browser, which opens
// the restored document next, loads a room of its own from the store, without the refused edit.
// A close that reads the mark at that point finds the document live and leaves alice's room open,
// and bob joins it and syncs the edit the store never took: the row fails on such a close.
func TestTheCloseOfARefusedAppendTakesItsRoomWhenTheRestoreCommitsFirst(t *testing.T) {
	t.Parallel()
	refusal := parkRefusal(t, deletedDocumentRefusal)
	service, artifactID := refusal.service, refusal.artifactID
	refusal.lift(t)

	refusal.let()
	waitForRefusedAppendClose(t, service)
	if service.instanceOf(service.srv.GetDoc(artifactID)) == refusal.refused {
		t.Fatalf("the room of %s still holds the instance whose append was refused for the delete, after the restore committed: it serves an edit its stored history does not hold", artifactID)
	}
	requireEnds(t, refusal.alice, "the close of the refused append left alice's browser on the room that took the edit the store refused")
	connectWithScope(t, refusal.serverURL, artifactID, "bob", "read-write", "before\n")
	if service.instanceOf(service.srv.GetDoc(artifactID)) == refusal.refused {
		t.Fatalf("bob's browser joined the room of %s whose append was refused, rather than a room loaded from the store", artifactID)
	}
}

// The control of the row above: the close of a refused append takes the instance whose append
// was refused and no other room. Here the delete's announcement closes alice's room while the
// refusal's close is parked (documentRemoved), the restore commits, and bob's browser loads a room
// of the restored document, a new instance under the same name (instanceOf, GetDoc). That room
// loaded from the store after the restore and holds nothing the store does not, so when the
// parked close is let go, bob's room stands and still answers him: the close checks, under the
// room's close gate, that the room still holds the refused instance (roomServer.closeOwned).
func TestTheCloseOfARefusedAppendLeavesTheRoomLoadedAfterTheRestoreOpen(t *testing.T) {
	t.Parallel()
	refusal := parkRefusal(t, deletedDocumentRefusal)
	service, artifactID := refusal.service, refusal.artifactID
	service.documentRemoved(poolguard.WithTransactionTracking(context.Background()), artifactID)
	requireEnds(t, refusal.alice, "the delete's announcement left alice's browser on the deleted document's room")
	refusal.lift(t)
	bob := connectWithScope(t, refusal.serverURL, artifactID, "bob", "read-write", "before\n")
	reloaded := service.instanceOf(service.srv.GetDoc(artifactID))
	if reloaded == nil || reloaded == refusal.refused {
		t.Fatalf("the room of %s bob loaded holds the instance whose append was refused, so nothing here is tested", artifactID)
	}

	refusal.let()
	waitForRefusedAppendClose(t, service)
	if held := service.instanceOf(service.srv.GetDoc(artifactID)); held != reloaded {
		t.Fatalf("the close of the refused append took the room of %s that bob loaded after the restore", artifactID)
	}
	requireRoomAnswers(t, bob, "the close of the refused append left bob on the room he loaded after the restore")
}
