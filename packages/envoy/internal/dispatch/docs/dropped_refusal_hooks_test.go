//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	parked := parkRefusal(t, deletedDocumentRefusal, TestHooks{Enabled: true})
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
