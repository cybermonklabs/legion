//go:build testhooks

package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A settlement commits its block-id stamp into the room while it holds the document's advisory
// lock, and the room's persistence worker, behind a full buffer of browser commits, waits on that
// same lock to store a browser's edit. The stamp's commit does not wait on the worker: ygo hands an
// update to a worker that is behind without waiting for it (persistUpdate). Before that, the
// commit blocked on the full buffer while the worker blocked on the lock the committer held, and
// neither moved until the lock holder's database session was ended (INFRA-6061's lock path).
//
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
		// A browser's edit: the worker's append of it waits on the lock this settlement holds.
		editAsPeer(t, service, room, replaceRun("before", "before, edited"))
		testwait.Eventually(t, "the worker's append to wait on the document's lock", func() bool { return waitingAdvisoryLocks(t, service.store) > 0 })
		fillPersistBuffer(live)
	}
	settleWithin(t, service, room, func() {
		// Ending the lock holder's session lets the worker take the lock, and the cycle unwinds.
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
