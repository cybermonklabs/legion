//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func startWork(t *testing.T, work func()) (id uint64, ended <-chan struct{}) {
	t.Helper()
	ids, done := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(done)
		ids <- goroutinetest.ID()
		work()
	}()
	return testwait.Receive(t, "the work's goroutine to start", ids), done
}

func awaitFailureAtInstanceLock(t *testing.T, failing uint64) {
	t.Helper()
	testwait.Until(t, "the failure to wait for the instance's lock", func() (string, bool) {
		trace, _ := goroutinetest.Trace(failing)
		return trace, strings.Contains(trace, "sync.Mutex.Lock") && strings.Contains(trace, "(*roomInstance).failDelivery")
	})
}

func repairLetGoFirst(t *testing.T, instance *roomInstance, failing uint64, fail func()) bool {
	t.Helper()
	instance.unstoredMu.Lock()
	unlock := sync.OnceFunc(instance.unstoredMu.Unlock)
	testcleanup.Add(t, unlock)
	if open := len(instance.delivery.repairs); open != 1 {
		t.Fatalf("the instance holds %d open repairs, want one", open)
	}
	repair := instance.delivery.repairs[0].slot

	fail()
	awaitFailureAtInstanceLock(t, failing)
	defer unlock()
	select {
	case <-repair.ready:
		return true
	default:
		return false
	}
}

func TestAnOpenRepairIsLetGoOnlyOnceItsInstanceHoldsTheReason(t *testing.T) {
	t.Parallel()
	const lateEdit = "TYPED ON THE CLOSED ISSUE"
	holdSettlement := func(t *testing.T, rig *storeHoldRig) (settlement uint64, proceed func(), ended <-chan struct{}) {
		t.Helper()
		hold, reached, release := holdFirst(t, rig.artifactID)
		var reads atomic.Int64
		rig.service.afterSettleAuthorsTake = func(room string) {
			if reads.Add(1) == 2 {
				hold(room)
			}
		}
		settlement, ended = startWork(t, func() { settleNow(rig.service, rig.artifactID) })
		testwait.Receive(t, "the settlement to send its repair and read the room again", reached)
		rig.queuedRepair(t)
		return settlement, release, ended
	}
	for _, path := range []struct {
		name        string
		start       func(t *testing.T, rig *storeHoldRig) (failing uint64, fail func(), ended <-chan struct{})
		issueClosed bool
	}{
		{name: "a settlement whose connection ends", start: func(t *testing.T, rig *storeHoldRig) (uint64, func(), <-chan struct{}) {
			settlement, proceed, ended := holdSettlement(t, rig)
			return settlement, func() {
				var connections int
				if err := rig.database.Pool.QueryRow(context.Background(), `
					select count(*) filter (where pg_terminate_backend(pid)) from pg_stat_activity
					where datname = current_database() and pid <> pg_backend_pid() and state = 'idle in transaction'
				`).Scan(&connections); err != nil || connections != 1 {
					t.Fatalf("ended %d connections (%v), want the settlement's alone", connections, err)
				}
				proceed()
			}, ended
		}},
		{name: "a backfill canceled as it waits for the document's lock", start: func(t *testing.T, rig *storeHoldRig) (uint64, func(), <-chan struct{}) {
			ctx, cancel := context.WithCancel(context.Background())
			testcleanup.Add(t, cancel)
			holder, err := rig.database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("begin the transaction that holds the document's lock: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if err := lockDocumentRoom(context.Background(), holder, rig.artifactID); err != nil {
				t.Fatalf("hold the document's lock: %v", err)
			}
			backfill, ended := startWork(t, func() { rig.service.backfillBlockIDs(ctx, rig.artifactID) })
			rig.queuedRepair(t)
			if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
				t.Fatalf("%d backends wait for the document's lock, want the backfill's", waiting)
			}
			return backfill, func() {
				cancel()
				if err := holder.Rollback(context.Background()); err != nil {
					t.Fatalf("let the document's lock go: %v", err)
				}
			}, ended
		}},
		{name: "a settlement that is the first to find its issue closed", issueClosed: true, start: func(t *testing.T, rig *storeHoldRig) (uint64, func(), <-chan struct{}) {
			writer := rig.writerSocket(t)
			closeIssueAgo(t, rig.database, "DOC-1", 2*time.Minute)
			settlement, proceed, ended := holdSettlement(t, rig)
			sendUpdate(t, writer, rig.artifactID, typedParagraph(t, lateEdit))
			rig.roomHoldsUnstored(t, lateEdit)
			return settlement, proceed, ended
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			readers := rig.watchedReaders(t, anEdit(heldEdit))
			editLiveTree(t, rig.service, rig.artifactID, appendUnidentifiedBlocks(t, heldEdit))
			awaitEveryReader(t, readers, heldEdit)
			waitForLandedAppends(t, rig.service, rig.artifactID)
			instance := rig.awaitLiveInstance(t, nil)
			roomFailed := watchRoomFailed(t, rig.service, rig.artifactID)

			failing, fail, ended := path.start(t, rig)
			rig.everySentThrough(t, readers)
			if repairLetGoFirst(t, instance, failing, fail) {
				t.Fatal("the open repair was let go before the instance held the reason: a send that waits for the repair can fail the room first, as an edit the store dropped")
			}
			testwait.Receive(t, "the work that held the repair to end", ended)
			for who, frames := range readers {
				requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
			}
			waitForRefusedAppendClose(t, rig.service)
			failure := instance.deliveryFailure()
			if path.issueClosed {
				if failure == nil || !strings.Contains(failure.Error(), "the document's issue is closed") || roomFailed() {
					t.Fatalf("the instance failed with %v (its room failed: %t), want the closed issue and no failed room", failure, roomFailed())
				}
				return
			}
			if failure == nil || errors.Is(failure, errStoreDropped) || !roomFailed() {
				t.Fatalf("the instance failed with %v (its room failed: %t), want the failure of the work that held the repair and a failed room", failure, roomFailed())
			}
		})
	}
}

func TestAnUnobservedCommitIsMarkedRefusedOnlyOnceItsInstanceHoldsTheReason(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	instance := service.instanceOf(live)
	if instance == nil {
		t.Fatal("the resident room lists no instance")
	}
	_, unobserved := peerEdit(t, live, appendBlocks(t, "A paragraph no observer saw.\n"))

	instance.unstoredMu.Lock()
	unlock := sync.OnceFunc(instance.unstoredMu.Unlock)
	testcleanup.Add(t, unlock)
	failing, classified := startWork(t, func() {
		service.classifyDrained(artifactID, instance, crdt.LoggedUpdate{Update: unobserved, Origin: &browserOrigin{}, Unobserved: true}, 1, true, readAsks{})
	})
	awaitFailureAtInstanceLock(t, failing)
	markedFirst := instance.cursor.droppedRefusal()
	unlock()
	testwait.Receive(t, "the unobserved commit to be classified", classified)
	if markedFirst {
		t.Fatal("the commit was marked refused before the instance held the reason: a settlement that reads the mark lets its repair go, and a send that waits for it can fail the room as an edit the store dropped")
	}
	if failure := instance.deliveryFailure(); !errors.Is(failure, errUnobservedCommit) {
		t.Fatalf("the instance failed with %v, want the unobserved commit", failure)
	}
	if !instance.cursor.droppedRefusal() {
		t.Fatal("the unobserved commit is not marked refused, so a later update of its room can still be stored")
	}
	awaitRecovered(t, service, artifactID)
}
