package docs

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEachUpdateTakesItsOwnWritersSuppressionSlot(t *testing.T) {
	t.Parallel()
	published, repaired := []byte("a published write's update"), []byte("a repair's update")
	publish := func(service *Service, slot *suppressSlot) {
		service.finishSuppressedPersistence(slot, published)
	}
	repair := func(service *Service, slot *suppressSlot) {
		service.recordSuppressedCommit(slot, repaired)
		service.finishSuppressedPersistence(slot, repaired)
	}
	for _, test := range []struct {
		name   string
		queued []func(*Service, *suppressSlot)
		handed [][]byte
	}{
		{"a published write queued first and a repair handed on first", []func(*Service, *suppressSlot){publish, repair}, [][]byte{repaired, published}},
		{"a repair queued first and a published write handed on first", []func(*Service, *suppressSlot){repair, publish}, [][]byte{published, repaired}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service := &Service{}
			slots := make([]*suppressSlot, len(test.queued))
			for index := range test.queued {
				slots[index] = service.prepareSuppressedPersistence("room")
			}
			for index, writer := range test.queued {
				writer(service, slots[index])
			}
			for _, update := range test.handed {
				if taken, _ := service.consumeSuppressedPersistence("room", update); !taken {
					t.Fatalf("%q went by as no writer's: it did not take its own writer's slot", update)
				}
			}
			requireSlotsQueued(t, service, "room", 0)
		})
	}
}

func TestARepairsUpdateWaitsForItsOwnWriterBehindAnotherWritersSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		service := &Service{}
		published, repaired := []byte("a published write's update"), []byte("a repair's update")
		ahead, own := service.prepareSuppressedPersistence("room"), service.prepareSuppressedPersistence("room")
		service.finishSuppressedPersistence(ahead, published)
		service.recordSuppressedCommit(own, repaired)
		consumed := startConsume(service, repaired)
		requireParked(t, consumed, "the repair's update, before its own writer finished")
		service.finishSuppressedPersistence(own, repaired)
		if !takenOnceFinished(t, consumed, "the repair's update, once its own writer finished") {
			t.Fatal("the repair's update went by as no writer's: it did not take its own writer's slot")
		}
		if taken, _ := service.consumeSuppressedPersistence("room", published); !taken {
			t.Fatal("the published write's update went by as no writer's")
		}
		requireSlotsQueued(t, service, "room", 0)
	})
}

func TestABrowsersUpdateWaitsOnTheFirstSlotAndTakesNone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		service := &Service{}
		firstUpdate, secondUpdate := []byte("the first writer's update"), []byte("the second writer's update")
		first, second := service.prepareSuppressedPersistence("room"), service.prepareSuppressedPersistence("room")
		consumed := startConsume(service, []byte("a browser's update"))
		requireParked(t, consumed, "the browser's update, before either writer finished")
		service.finishSuppressedPersistence(second, secondUpdate)
		requireParked(t, consumed, "the browser's update, once the second slot was finished and before the first")
		service.finishSuppressedPersistence(first, firstUpdate)
		if takenOnceFinished(t, consumed, "the browser's update, once the first writer finished") {
			t.Fatal("a browser's update took a writer's slot")
		}
		requireSlotsQueued(t, service, "room", 2)
		for _, update := range [][]byte{firstUpdate, secondUpdate} {
			if taken, _ := service.consumeSuppressedPersistence("room", update); !taken {
				t.Fatalf("%q went by as no writer's", update)
			}
		}
		requireSlotsQueued(t, service, "room", 0)
	})
}

func startConsume(service *Service, update []byte) <-chan bool {
	consumed := make(chan bool, 1)
	go func() {
		taken, _ := service.consumeSuppressedPersistence("room", update)
		consumed <- taken
	}()
	return consumed
}

func requireParked(t *testing.T, consumed <-chan bool, what string) {
	t.Helper()
	testwait.Idle(t, time.Minute, "a wait on a slot that also ended on a timer of its own would let the update go by within the minute")
	select {
	case taken := <-consumed:
		t.Fatalf("%s: it went by (took a slot: %t)", what, taken)
	default:
	}
}

func takenOnceFinished(t *testing.T, consumed <-chan bool, what string) bool {
	t.Helper()
	synctest.Wait()
	select {
	case taken := <-consumed:
		return taken
	default:
		t.Fatalf("%s: it still waits before any time has passed, so the writer's end does not wake it", what)
		return false
	}
}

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

func storedBlocksWithoutID(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	stored := loadDocument(t, service.persistence.(*PgVersioned), artifactID)
	if markdown := docMarkdown(stored.Doc); !strings.Contains(markdown, "added") {
		t.Fatalf("the stored document renders %q, without the block the settlement stamps", markdown)
	}
	tree, err := treeOf(stored.Doc)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	return pmdoc.BlockIDRepairCount(tree)
}

func requireSlotsQueued(t *testing.T, service *Service, room string, want int) {
	t.Helper()
	service.suppressMu.Lock()
	queued := len(service.suppressed[room])
	service.suppressMu.Unlock()
	if queued != want {
		t.Fatalf("%d suppression slots queued for the room, want %d", queued, want)
	}
}
