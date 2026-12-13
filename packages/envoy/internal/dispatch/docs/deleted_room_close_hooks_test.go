//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// openRoomAcrossDelete opens a document of issue DOC-1 in alice's browser, commits the delete
// with none of its closes (markDocumentDeleted), holds the room's persistence and has alice type
// over the document's first paragraph, and returns once her keystroke is handed to the room's
// persistence and held there. asks seeds an ask block into the document, indexed and written
// into it with the fleet serving two builds, so a restore has an ask state to write
// (WriteDocumentAskStates).
func openRoomAcrossDelete(t *testing.T, asks bool) outlivedRoom {
	t.Helper()
	database := storetest.Open(t)
	seed, first := "before", "before"
	if asks {
		serveTwoBuilds(t, database)
		seed, first = "Context\n\n"+regionBlock, "Context"
	}
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	service.hooks = newTestHooks(TestHooks{Enabled: true})
	seedServiceText(t, service, artifactID, seed)
	if asks {
		settleCurrentGeneration(t, service, artifactID)
	}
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
	typeOver(t, alice, first, refusedKeystrokeText)
	testwait.Until(t, "alice's keystroke to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
	return outlivedRoom{database: database, service: service, serverURL: server.URL, artifactID: artifactID,
		alice: alice, instance: instance, text: text, begun: begun}
}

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
	room := openRoomAcrossDelete(t, false)
	if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
		t.Fatal(err)
	}
	room.requireHeldAcrossTheRestore(t)

	room.requireNothingStored(t)
}

// restoreInRouteOrder commits the restore as api.restoreArtifact orders it, with the write into
// the document that route makes (WriteDocumentAskStates): the owner's lock, the clear of the mark
// queued on the transaction's write phase, so that it runs at the commit and the row still reads
// deleted until then, the ask's row, and then the ask's state written through the document's room.
// It answers rather than failing the test, as restoreDocument does.
func restoreInRouteOrder(service *Service, issueKey, artifactID string, ask model.Ask, restorer model.Actor) error {
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the restore of %s: %w", artifactID, err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		return fmt.Errorf("take %s's owner lock for the restore: %w", issueKey, err)
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1`, artifactID)
		return nil
	}); err != nil {
		return fmt.Errorf("queue the clear of the mark of %s: %w", artifactID, err)
	}
	if err := writeAskRowIn(ctx, tx, ask); err != nil {
		return err
	}
	if err := service.WriteDocumentAskStates(joined, artifactID, []model.Ask{ask}, restorer); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// The restore of a document whose room stayed open across the delete writes the document's ask
// states through that room (WriteDocumentAskStates), and queues the clear of the mark on its
// write phase ahead of them, so the document still reads deleted when the write reads it
// (api.restoreArtifact). A write that forks the room warm stores the room's queued updates ahead
// of its own, and the gate refuses that flush for the room's keystroke, which would answer the
// restore 500. The room is behind the document's count of deletes, so the write forks the stored
// document instead and stores nothing of the room: the restore answers, writes the ask's state,
// and nothing alice typed after the delete is stored once the hold has passed.
func TestARestoreInItsOwnOrderDoesNotFailOnARoomOpenAcrossTheDelete(t *testing.T) {
	t.Parallel()
	room := openRoomAcrossDelete(t, true)
	region := blockAskOn(t, room.service, room.artifactID, "region")

	restorer := model.Actor{Kind: "user", ID: "alice"}
	if err := restoreInRouteOrder(room.service, "DOC-1", room.artifactID, withdrawnAsk(region, restorer), restorer); err != nil {
		t.Fatalf("restore the document, writing its ask states through a room that was open across the delete: %v", err)
	}
	room.requireHeldAcrossTheRestore(t)

	stored := storedMarkdown(t, room.database, room.artifactID)
	if !strings.Contains(stored, `state="resolved"`) {
		t.Fatalf("the store renders %q, without the withdrawn ask's state, so the restore wrote nothing and nothing here is tested", stored)
	}
	text, _, _ := strings.Cut(stored, ":::ask")
	want, _, _ := strings.Cut(room.text, ":::ask")
	if text != want {
		t.Fatalf("the store renders %q before the ask's block, want %q, the text at the delete", text, want)
	}
	room.requireNothingStored(t)
}
