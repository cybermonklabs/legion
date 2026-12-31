//go:build testhooks

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStampIsStoredAfterTwoWritersCommittedOutOfTheirSlotsOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs == 0 {
		t.Fatal("the room has no block to stamp: the settlement would write no stamp")
	}
	waitForPersistedProofText(t, service.store, artifactID, "before\n\nadded\n")
	if repairs := storedBlocksWithoutID(t, service, artifactID); repairs != 1 {
		t.Fatalf("the store holds %d blocks without an id before the settlement, want the 1 it is to stamp", repairs)
	}
	live := service.srv.GetDoc(artifactID)
	first, second := service.prepareSuppressedPersistence(artifactID), service.prepareSuppressedPersistence(artifactID)
	publish := func(slot *suppressSlot, markdown string) {
		_, update := peerEdit(t, live, appendBlocks(t, markdown))
		origin := &liveWriteOrigin{slot: slot}
		if _, err := service.applyCaptured(ctx, artifactID, origin, func(doc *crdt.Doc) error {
			return crdt.ApplyUpdateV1(doc, update, origin)
		}); err != nil {
			t.Fatalf("publish %q: %v", markdown, err)
		}
	}
	publish(second, "The second writer's paragraph.\n")
	publish(first, "The first writer's paragraph.\n")

	var reached bool
	service.afterSettleReconcile = func(room string) {
		if room != artifactID || reached {
			return
		}
		reached = true
		testwait.Eventually(t, "the stamp's update to reach the room's persistence", func() bool {
			state := service.lockExistingState(artifactID)
			if state == nil {
				return true
			}
			defer service.unlockState(artifactID, state)
			for _, class := range state.updateClasses {
				if !class.durable {
					return class.handed
				}
			}
			return true
		})
	}
	settleCurrentGeneration(t, service, artifactID)
	service.afterSettleReconcile = nil
	if !reached {
		t.Fatal("the settlement never reached the window between its stamp and its store")
	}
	if failure := service.roomFailure(artifactID); failure != nil {
		t.Fatalf("the room failed: %v", failure)
	}
	requireNoSuppressedSlots(t, service, artifactID, "after the stamp")
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
		t.Fatalf("the room holds %d blocks without an id: the settlement wrote no stamp", repairs)
	}
	if repairs := storedBlocksWithoutID(t, service, artifactID); repairs != 0 {
		t.Fatalf("the store holds %d blocks without an id: the stamp was not stored", repairs)
	}
}
