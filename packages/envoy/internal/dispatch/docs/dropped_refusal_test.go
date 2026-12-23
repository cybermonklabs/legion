package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
	connectCurrentPage(t, parked.database, parked.serverURL, artifactID, "bob", "read-write", stored)
}

func TestARoomThatDroppedARefusedUpdateStoresNoLaterOne(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			parked := parkRefusal(t, refusal)
			parked.lift(t)

			typeOver(t, parked.alice, refusedKeystrokeText, laterKeystrokeText)
			// The room holds alice's keystroke. Its answer to a request for its document would not
			// say so: the refused instance has failed, so it sends no document message again (the
			// store hold, send_hold.go).
			testwait.Until(t, "the room to hold alice's keystroke once the refusal was lifted (the room's text)", func() (string, bool) {
				markdown := residentRoomMarkdown(t, parked.service, parked.artifactID)
				return markdown, strings.Contains(markdown, laterKeystrokeText)
			})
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
	// The restore keeps the count the delete raised, and its write is made at that count.
	precondition := madeAtCurrent(t, parked.database, artifactID)
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := restoreDocumentIn(ctx, tx, "DOC-1", artifactID); err != nil {
			return err
		}
		_, err := service.ApplyOps(withLifecycleWrite(withOwnerVerified(ctx)), artifactID,
			[]model.EditOp{{Op: "insert", After: "end", Markdown: "Written by the restore.\n"}}, restorer, precondition)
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
