package docs

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const persistBuffer = 256

func fillPersistBuffer(live *crdt.Doc) {
	for index := range persistBuffer {
		live.Transact(func(tx *crdt.Transaction) { tx.GetMap("backpressure").Set(tx, "counter", index) }, "peer")
	}
}

<<<<<<< ours
// A settlement whose stamp's update the room's worker is waiting on - the worker waits for the
// stamp's suppression slot, which the settlement finishes only at its commit (finishSlots) - writes
// its second repair into the room behind a full buffer of browser commits. The second repair's
// commit does not wait on the worker (persistUpdate). Before that, it blocked on the full buffer
// while the worker waited on the slot only the blocked settlement could finish, and neither moved
// until the room's slots were purged (INFRA-6061's slot path).
//
||||||| base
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

// A settlement whose stamp's update the room's worker is waiting on - the worker waits for the
// stamp's suppression slot, which the settlement finishes only at its commit (finishSlots) - writes
// its second repair into the room behind a full buffer of browser commits. The second repair's
// commit does not wait on the worker (persistUpdate). Before that, it blocked on the full buffer
// while the worker waited on the slot only the blocked settlement could finish, and neither moved
// until the room's slots were purged (INFRA-6061's slot path).
//
=======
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

>>>>>>> theirs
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

//nolint:paralleltest // it reads every goroutine's stack in the process to find the browser's read loop waiting in ygo.
func TestABrowsersEditWaitsWhileTheRoomsUpdatesQueuePastItsBuffer(t *testing.T) {
	service, room := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, room, "before")
	browser := connectBrowser(t, newTestServer(t, service).URL, room, "carol")
	live := service.srv.GetDoc(room)
	unlock := holdDocumentLock(t, service.store, room)
	editAsBrowser(t, service, room, browser, "before, edited\n")
	testwait.Eventually(t, "the worker's append to wait on the document's lock", func() bool { return waitingAdvisoryLocks(t, service.store) > 0 })
	queued := make(chan struct{})
	go func() {
		defer close(queued)
		fillPersistBuffer(live)
		live.Transact(func(tx *crdt.Transaction) { tx.GetMap("backpressure").Set(tx, "queued", true) }, "peer")
	}()
	select {
	case <-queued:
	case <-testwait.Context(t).Done():
		t.Error("the commits past the buffer did not return by the test's give-up: a commit into the room waited on its persistence worker")
		unlock()
		testwait.Receive(t, "the commits past the buffer to return once the lock was released", queued)
		t.FailNow()
	}

	applied, unsubscribe := sendAsBrowser(t, service, room, browser, "before, edited\n\nafter\n")
	defer unsubscribe()
	testwait.Eventually(t, "the browser's read loop to wait in ygo's awaitPersistence, or the room to apply the browser's edit", func() bool {
		return readLoopWaitsOnPersistence() || isClosed(applied)
	})
	if isClosed(applied) {
		t.Fatal("the room applied the browser's edit while its updates queued past the persistence channel: storage lag no longer slows a browser")
	}
	unlock()
	testwait.Receive(t, "the room to apply the browser's edit once its worker could store again", applied)
	if failure := service.roomFailure(room); failure != nil {
		t.Fatalf("the room failed: %v", failure)
	}
	waitForPersistedProofText(t, service.store, room, "before, edited\n\nafter\n")
}

func readLoopWaitsOnPersistence() bool {
	return slices.ContainsFunc(goroutinetest.Traces(), func(stack string) bool {
		return strings.Contains(stack, "provider/websocket.(*room).awaitPersistence") && strings.Contains(stack, "provider/websocket.(*peer).applySyncUpdate")
	})
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func settleWithin(t *testing.T, service *Service, room string, unwind func()) {
	t.Helper()
	expired := testwait.Context(t).Done()
	settled := make(chan struct{})
	watched := make(chan struct{})
	fired := false
	var parked string
	go func() {
		defer close(watched)
		select {
		case <-settled:
			return
		case <-expired:
		}
		fired = true
		for _, stack := range goroutinetest.Traces() {
			if strings.Contains(stack, "provider/websocket.(*Server).loadRoom") && strings.Contains(stack, "settle") {
				parked = stack
			}
		}
		unwind()
	}()
	func() {
		defer func() {
			close(settled)
			<-watched
		}()
		settleCurrentGeneration(t, service, room)
	}()
	if fired {
		t.Fatalf("the settlement did not return by the test's give-up: a commit into the room waited on its persistence worker\n%s", parked)
	}
}
