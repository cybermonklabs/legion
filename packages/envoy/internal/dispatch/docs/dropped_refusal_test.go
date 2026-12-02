package docs

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// laterKeystrokeText is what alice types over the refused keystroke's text, once the refusal has
// been lifted.
const laterKeystrokeText = "typed once the refusal was lifted"

// storedRowsOf is how many of artifactID's stored updates insert items of client. The items are
// read off each update without integrating it (crdt.ContentIDsFromUpdateV1), so an update whose
// items build on items the store never took counts as well: a state vector read from an update
// counts a client only from its clock zero (crdt.EncodeStateVectorFromUpdate), which such an
// update's items do not start at.
func storedRowsOf(t *testing.T, database *store.Store, artifactID string, client crdt.ClientID) int {
	t.Helper()
	holding := 0
	for _, row := range storedRows(t, database, artifactID) {
		ids, err := crdt.ContentIDsFromUpdateV1(row.update)
		if err != nil {
			t.Fatalf("read the items of stored update %d: %v", row.version, err)
		}
		if len(ids.Inserts.Ranges(client)) > 0 {
			holding++
		}
	}
	return holding
}

// requireNothingOfAliceStored fails unless no stored update of the document holds anything alice
// typed, and then that, once the refused instance's close has run, alice's socket is ended and a
// browser that opens the document next loads the text the store holds, which holds neither of
// her keystrokes.
func requireNothingOfAliceStored(t *testing.T, parked parkedRefusal) {
	t.Helper()
	service, artifactID := parked.service, parked.artifactID
	if stored := storedRowsOf(t, parked.database, artifactID, parked.alice.Doc.ClientID()); stored != 0 {
		t.Fatalf("%d stored updates of %s hold what alice typed into the room whose first keystroke the gate refused (%s): the store holds an update of that room whose predecessor it never took",
			stored, artifactID, parked.refusal.name)
	}
	parked.let()
	waitForRefusedAppendClose(t, service)
	requireEnds(t, parked.alice, "the close of the refused append left alice's browser on the room that took the edits the store refused")
	stored := storedMarkdown(t, parked.database, artifactID)
	if strings.Contains(stored, refusedKeystrokeText) || strings.Contains(stored, laterKeystrokeText) {
		t.Fatalf("the store renders %q, which holds a keystroke of alice's", stored)
	}
	connectWithScope(t, parked.serverURL, artifactID, "bob", "read-write", stored)
}

// A room whose browser update the gate refused, for the delete or for the closed issue, holds an
// edit its stored history does not: the update leaves the room's queue unstored (StoreUpdateContext
// drops it), and the room is closed for it. Until that close has run, the room goes on taking its
// browsers' keystrokes, and each of them can build on the refused one - here alice types over the
// very text her refused keystroke typed. Once the refusal is lifted (the restore, the reopen) the
// gate admits such a keystroke again, so the room's persistence stored it, and the stored history
// held an update whose predecessor it never took: a document every load of which parks the
// keystroke, while the browsers of the room that took both saw them. Here the refused keystroke's
// close is parked (beforeRefusedAppendClose), the refusal is lifted, alice types again and the
// room's persistence is waited out: nothing she typed may be stored, and once the close runs, a
// fresh load reads what the store holds.
func TestARoomThatDroppedARefusedUpdateStoresNoLaterOne(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			parked := parkRefusal(t, refusal)
			parked.lift(t)

			typeOver(t, parked.alice, refusedKeystrokeText, laterKeystrokeText)
			// The room answers alice's messages in order, so its answer to the request that follows
			// the keystroke says it has taken it and recorded its class.
			requireRoomAnswers(t, parked.alice, "alice's room after her keystroke once the refusal was lifted")
			if markdown := residentRoomMarkdown(t, parked.service, parked.artifactID); !strings.Contains(markdown, laterKeystrokeText) {
				t.Fatalf("the room reads %q, without alice's keystroke once the refusal was lifted, so nothing here is tested", markdown)
			}
			waitForLandedAppends(t, parked.service, parked.artifactID)
			requireNothingOfAliceStored(t, parked)
		})
	}
}

// Every writer that renders the room's state stores the room's queued updates ahead of its own
// (Ledger.flushThrough), the restore's among them: it writes the restored document's ask blocks
// in a live write of its own transaction (WriteDocumentAskStates), which forks the resident room.
// So the room's persistence is not the one path to the store a keystroke queued behind the
// refused one has: a restore on this process that read the room stored that keystroke in its own
// transaction, which reads the document live. Here the room's appends are held
// (HoldRoomPersistence) while alice types once more, so her keystroke is queued and its append
// waits; the restore then commits with a live write in its transaction, as api.restoreArtifact
// writes the ask states, under the owner-verified lifecycle context it gives that write; and once
// the hold has passed, nothing alice typed may be stored.
func TestARestoresWriteStoresNoKeystrokeQueuedBehindADroppedRefusal(t *testing.T) {
	t.Parallel()
	parked := parkRefusal(t, deletedDocumentRefusal)
	service, artifactID := parked.service, parked.artifactID
	// Long enough for the restore below to commit while alice's append waits, which the row
	// checks once it has.
	const hold = 3 * time.Second
	if err := service.HoldRoomPersistence(artifactID, hold); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	typeOver(t, parked.alice, refusedKeystrokeText, laterKeystrokeText)
	testwait.Until(t, "alice's keystroke to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})

	restorer := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := restoreDocumentIn(ctx, tx, "DOC-1", artifactID); err != nil {
			return err
		}
		_, err := service.ApplyOps(withLifecycleWrite(withOwnerVerified(ctx)), artifactID,
			[]model.EditOp{{Op: "insert", After: "end", Markdown: "Written by the restore.\n"}}, restorer, nil)
		return err
	}); err != nil {
		t.Fatalf("restore the document with a write of its own: %v", err)
	}
	if !service.hasDurableAppend(artifactID) {
		t.Fatalf("alice's held append finished before the restore committed, so the restore's write met no queued keystroke and nothing here is tested")
	}
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, parked.database, artifactID); !strings.Contains(stored, "Written by the restore.") {
		t.Fatalf("the store renders %q, without the restore's own write", stored)
	}
	requireNothingOfAliceStored(t, parked)
}

// The mark of a dropped update is taken while the room's lock is still held. The persistence
// worker's append gives the document's lock back before it returns the gate's refusal, and the
// refused update stays in the room's queue until that call returns, so a writer that was waiting
// for the lock reads the queue in the gap: if the mark were taken after the call, it would find
// the refused update still queued and no mark. The realistic writer is the restore of the
// document: with a withdrawn ask it writes the ask's state through the live room
// (WriteDocumentAskStates), which stores the room's queued updates ahead of its own write
// (Ledger.flushThrough) with the gate reading the document live, restored. Here the worker is held
// once its append has given everything back (afterAppendRelease), a restore with a withdrawn ask
// commits meanwhile, and the worker is let go: nothing alice typed after the delete may be stored,
// and the text outside the ask's block is what it was at the delete.
func TestARefusedAppendsMarkIsTakenBeforeItsLockIsGivenBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	serveTwoBuilds(t, database)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
	// Settlement indexes the ask the restore withdraws below and writes its state into the block,
	// so what the store holds from here on is what alice's browser connects on.
	settleCurrentGeneration(t, service, artifactID)
	region := blockAskOn(t, service, artifactID, "region")
	waitForLandedAppends(t, service, artifactID)
	atDelete := storedMarkdown(t, database, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", atDelete)
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which has no hook after an append gave its locks back", service.persistence)
	}
	// The release is a cleanup as well, registered after the service's shutdown and so run before
	// it, so a row that fails while the worker is held leaves no shutdown waiting on it.
	parked, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)
	var first sync.Once
	appends.afterAppendRelease = func(room string) {
		if room != artifactID {
			return
		}
		first.Do(func() {
			close(parked)
			<-release
		})
	}

	deletedDocumentRefusal.refuse(t, database, artifactID)
	typeOver(t, alice, "Context", refusedKeystrokeText)
	testwait.Receive(t, "the worker's refused append to give back the room's lock", parked)

	restorer := model.Actor{Kind: "user", ID: "alice"}
	restored := make(chan error, 1)
	go func() {
		restored <- joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			if err := restoreDocumentIn(ctx, tx, "DOC-1", artifactID); err != nil {
				return err
			}
			return service.WriteDocumentAskStates(ctx, artifactID, []model.Ask{withdrawnAsk(region, restorer)}, restorer)
		})
	}()
	if err := testwait.Receive(t, "the restore with a withdrawn ask to commit while the worker is held", restored); err != nil {
		t.Fatalf("restore the document with a withdrawn ask: %v", err)
	}

	let()
	waitForRefusedAppendClose(t, service)
	stored := storedMarkdown(t, database, artifactID)
	if !strings.Contains(stored, `state="resolved"`) {
		t.Fatalf("the store renders %q, without the withdrawn ask's state, so the restore wrote nothing through the room and nothing here is tested", stored)
	}
	if rows := storedRowsOf(t, database, artifactID, alice.Doc.ClientID()); rows != 0 {
		t.Fatalf("%d stored updates of %s hold what alice typed after the delete: a writer that took the lock the refused append had given back stored the update the gate refused", rows, artifactID)
	}
	text, _, _ := strings.Cut(stored, ":::ask")
	want, _, _ := strings.Cut(atDelete, ":::ask")
	if text != want {
		t.Fatalf("the store renders %q before the ask's block, want %q, the text at the delete", text, want)
	}
	requireEnds(t, alice, "the close of the refused append left alice's browser on the room that took the edit the store refused")
	connectWithScope(t, server.URL, artifactID, "bob", "read-write", stored)
}
