//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARoomThatDroppedARefusedUpdateStoresNoLaterOne(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			parked := parkRefusal(t, refusal)
			parked.lift(t)

			typeOver(t, parked.alice, refusedKeystrokeText, laterKeystrokeText)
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
	if err := service.HoldRoomPersistence(artifactID, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releasePersistenceHold(artifactID) })
	typeOver(t, parked.alice, refusedKeystrokeText, laterKeystrokeText)
	testwait.Until(t, "alice's keystroke to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})

	restorer := model.Actor{Kind: "user", ID: "alice"}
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
	service.hooks.releasePersistenceHold(artifactID)
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, parked.database, artifactID); !strings.Contains(stored, "Written by the restore.") {
		t.Fatalf("the store renders %q, without the restore's own write", stored)
	}
	requireNothingOfAliceStored(t, parked)
}
