package docs

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
<<<<<<< ours
||||||| base
	"github.com/sjawhar/envoy/internal/testwait"
=======
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
>>>>>>> theirs
)

const laterKeystrokeText = "typed once the refusal was lifted"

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

func requireNothingOfAliceStored(t *testing.T, parked parkedRefusal) {
	t.Helper()
	artifactID := parked.artifactID
	if stored := storedRowsOf(t, parked.database, artifactID, parked.alice.Doc.ClientID()); stored != 0 {
		t.Fatalf("%d stored updates of %s hold what alice typed into the room whose first keystroke the gate refused (%s): the store holds an update of that room whose predecessor it never took",
			stored, artifactID, parked.refusal.name)
	}
	parked.let()
	parked.waitForClose(t)
	requireEnds(t, parked.alice, "the close of the refused append left alice's browser on the room that took the edits the store refused")
	stored := storedMarkdown(t, parked.database, artifactID)
	if strings.Contains(stored, refusedKeystrokeText) || strings.Contains(stored, laterKeystrokeText) {
		t.Fatalf("the store renders %q, which holds a keystroke of alice's", stored)
	}
	connectWithScope(t, parked.serverURL, artifactID, "bob", "read-write", stored)
}
<<<<<<< ours
||||||| base

// A room whose browser update the gate refused, for the delete or for the closed issue, holds an
// edit its stored history does not: the update leaves the room's queue unstored (StoreUpdateStored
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
	parked := parkRefusal(t, deletedDocumentRefusal)
	service, artifactID := parked.service, parked.artifactID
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
=======

func TestARoomThatDroppedARefusedUpdateStoresNoLaterOne(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			parked := parkRefusal(t, refusal)
			parked.lift(t)

			typeOver(t, parked.alice, refusedKeystrokeText, laterKeystrokeText)
			requireRoomAnswers(t, parked.alice, "alice's room after her keystroke once the refusal was lifted")
			if markdown := residentRoomMarkdown(t, parked.service, parked.artifactID); !strings.Contains(markdown, laterKeystrokeText) {
				t.Fatalf("the room reads %q, without alice's keystroke once the refusal was lifted, so nothing here is tested", markdown)
			}
			waitForLandedAppends(t, parked.service, parked.artifactID)
			requireNothingOfAliceStored(t, parked)
		})
	}
}

func TestARestoresWriteStoresNoKeystrokeQueuedBehindADroppedRefusal(t *testing.T) {
	t.Parallel()
	parked := parkRefusal(t, deletedDocumentRefusal)
	service, artifactID := parked.service, parked.artifactID
	if err := service.HoldRoomPersistenceUntilFlush(artifactID, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releaseFlushHold(artifactID) })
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
	service.hooks.releaseFlushHold(artifactID)
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, parked.database, artifactID); !strings.Contains(stored, "Written by the restore.") {
		t.Fatalf("the store renders %q, without the restore's own write", stored)
	}
	requireNothingOfAliceStored(t, parked)
}
>>>>>>> theirs
