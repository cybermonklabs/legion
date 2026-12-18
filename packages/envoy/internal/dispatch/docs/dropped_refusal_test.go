package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
func requireNothingOfAliceStored(t *testing.T, pendingEntry pausedRefusal) {
	t.Helper()
	artifactID := pendingEntry.artifactID
	if stored := storedRowsOf(t, pendingEntry.database, artifactID, pendingEntry.alice.Doc.ClientID()); stored != 0 {
		t.Fatalf("%d stored updates of %s hold what alice typed into the room whose first keystroke the gate refused (%s): the store holds an update of that room whose predecessor it never took",
			stored, artifactID, pendingEntry.refusal.name)
	}
	pendingEntry.let()
	pendingEntry.waitForClose(t)
	requireEnds(t, pendingEntry.alice, "the close of the refused append left alice's browser on the room that took the edits the store refused")
	stored := storedMarkdown(t, pendingEntry.database, artifactID)
	if strings.Contains(stored, refusedKeystrokeText) || strings.Contains(stored, laterKeystrokeText) {
		t.Fatalf("the store renders %q, which holds a keystroke of alice's", stored)
	}
	connectWithScope(t, pendingEntry.serverURL, artifactID, "bob", "read-write", stored)
}

// A room whose browser update the gate refused, for the delete or for the closed issue, holds an
// edit its stored history does not: the update leaves the room's queue unstored (StoreUpdateStored
// drops it), and the room is closed for it. Until that close has run, the room goes on taking its
// browsers' keystrokes, and each of them can build on the refused one - here alice types over the
// very text her refused keystroke typed. Once the refusal is lifted (the restore, the reopen) the
// gate admits such a keystroke again, so the room's persistence stored it, and the stored history
// held an update whose predecessor it never took: a document every load of which leaves pending the
// keystroke, while the browsers of the room that took both saw them. Here the refused keystroke's
// close is paused (beforeRefusedAppendClose), the refusal is lifted, alice types again and the
// room's persistence is waited out: nothing she typed may be stored, and once the close runs, a
// fresh load reads what the store holds.
func TestARoomThatDroppedARefusedUpdateStoresNoLaterOne(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			pendingEntry := pauseRefusal(t, refusal)
			pendingEntry.lift(t)

			typeOver(t, pendingEntry.alice, refusedKeystrokeText, laterKeystrokeText)
			// The room answers alice's messages in order, so its answer to the request that follows
			// the keystroke says it has taken it and recorded its class.
			requireRoomAnswers(t, pendingEntry.alice, "alice's room after her keystroke once the refusal was lifted")
			if markdown := residentRoomMarkdown(t, pendingEntry.service, pendingEntry.artifactID); !strings.Contains(markdown, laterKeystrokeText) {
				t.Fatalf("the room reads %q, without alice's keystroke once the refusal was lifted, so nothing here is tested", markdown)
			}
			waitForLandedAppends(t, pendingEntry.service, pendingEntry.artifactID)
			requireNothingOfAliceStored(t, pendingEntry)
		})
	}
}

// Every writer that renders the room's state stores the room's queued updates ahead of its own
// (Ledger.flushThrough), an earlier build's restore among them: it wrote the restored document's
// ask blocks in a live write of its own transaction, which forks the resident room. No route of
// this build restores a document; the test stands in for that restore with the mark's clear and a
// live write in one transaction. So the room's persistence is not the one path to the store a
// keystroke queued behind the refused one has: a restore on a process that read the room stored
// that keystroke in its own transaction, which reads the document live. Here the room's appends
// are held (HoldRoomPersistence) while alice types once more, so her keystroke is queued and its
// append waits; the restore then commits with a live write in its transaction, as that build's
// restore wrote the ask states, under the owner-verified lifecycle context it gave that write; and
// once the hold has passed, nothing alice typed may be stored.
func TestARestoresWriteStoresNoKeystrokeQueuedBehindADroppedRefusal(t *testing.T) {
	t.Parallel()
	pendingEntry := pauseRefusal(t, deletedDocumentRefusal)
	service, artifactID := pendingEntry.service, pendingEntry.artifactID
	// Long enough for the restore below to commit while alice's append waits, which the row
	// checks once it has.
	const hold = 3 * time.Second
	if err := service.HoldRoomPersistence(artifactID, hold); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	typeOver(t, pendingEntry.alice, refusedKeystrokeText, laterKeystrokeText)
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
	if stored := storedMarkdown(t, pendingEntry.database, artifactID); !strings.Contains(stored, "Written by the restore.") {
		t.Fatalf("the store renders %q, without the restore's own write", stored)
	}
	requireNothingOfAliceStored(t, pendingEntry)
}
