//go:build testhooks

package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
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
	service.settleSeams.afterSettleLock = func(got string) {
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
	service.settleSeams.afterSettleLock = nil
	if !held {
		t.Fatal("the settlement never took the document's lock")
	}
	if failure := service.roomFailure(room); failure != nil {
		t.Fatalf("the room failed: %v", failure)
	}
	waitForPersistedProofText(t, service.store, room, "before, edited\n\nadded\n")
}
