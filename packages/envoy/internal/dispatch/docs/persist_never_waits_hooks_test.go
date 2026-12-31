//go:build testhooks

package docs

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // settleWithin reads every goroutine's stack in the process when it fails.
func TestASettlementsCommitDoesNotWaitOnAWorkerWaitingOnItsLock(t *testing.T) {
	service, room := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, room, "before")
	settleCurrentGeneration(t, service, room)
	editLiveTree(t, service, room, appendUnidentifiedBlocks(t, "added"))
	live := service.srv.GetDoc(room)
	var held bool
	service.afterSettleLock = func(got string) {
		if got != room || held {
			return
		}
		held = true
		editAsPeer(t, service, room, replaceRun("before", "before, edited"))
		testwait.Eventually(t, "the worker's append to wait on the document's lock", func() bool { return waitingAdvisoryLocks(t, service.store) > 0 })
		fillPersistBuffer(live)
	}
	settleWithin(t, service, room, func() {
		endRoomLockHolders(t, service)
	})
	service.afterSettleLock = nil
	if !held {
		t.Fatal("the settlement never took the document's lock")
	}
	if failure := service.roomFailure(room); failure != nil {
		t.Fatalf("the room failed: %v", failure)
	}
	waitForPersistedProofText(t, service.store, room, "before, edited\n\nadded\n")
}

//nolint:paralleltest // settleWithin reads every goroutine's stack in the process when it fails.
func TestASettlementsSecondRepairDoesNotWaitOnAWorkerWaitingOnItsStamp(t *testing.T) {
	service, room := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, room, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	service.settleRoom(room, 0)
	answerBlockAsk(t, service, room)
	editLiveTree(t, service, room, appendUnidentifiedBlocks(t, "added"))
	live := service.srv.GetDoc(room)
	var held bool
	service.afterSettleReconcile = func(got string) {
		if got != room || held {
			return
		}
		held = true
		testwait.Eventually(t, "the worker to take the stamp's update", func() bool {
			state := service.lockExistingState(room)
			if state == nil {
				return false
			}
			defer service.unlockState(room, state)
			for _, class := range state.updateClasses {
				if !class.durable {
					return class.handed
				}
			}
			return false
		})
		fillPersistBuffer(live)
	}
	settleWithin(t, service, room, func() { service.purgeSuppressedPersistence(room) })
	service.afterSettleReconcile = nil
	if !held {
		t.Fatal("the settlement never reached the window between its stamp and its repairs")
	}
	if failure := service.roomFailure(room); failure != nil {
		t.Fatalf("the room failed: %v", failure)
	}
	requireNoSuppressedSlots(t, service, room, "after the settlement")
}
