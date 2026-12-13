//go:build testhooks

package docs

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// settlementBarrier is a settlement hook (afterSettleLock, afterSettleReconcile) that holds each
// settlement calling it until all n have called it or wait on their project's copy lock
// (lockProjectCopies). It runs on settlement's goroutine, so a failed read is reported with
// t.Errorf and lets the settlement go on.
func settlementBarrier(t *testing.T, service *Service, n int) func(string) {
	t.Helper()
	var mu sync.Mutex
	arrived := 0
	return func(string) {
		mu.Lock()
		arrived++
		mu.Unlock()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			waiting, err := storetest.CountLockWaits(context.Background(), service.store, copyLockWait)
			if err != nil {
				t.Errorf("count the settlements waiting on the copy lock: %v", err)
				return
			}
			mu.Lock()
			reached := arrived
			mu.Unlock()
			if reached+waiting >= n {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Errorf("settlements never all reached the barrier or the copy lock")
	}
}

// Three copies of one open ask on a project's documents, settling at once after settlement retracts
// the ask, open one ask between them. A project document's owner row is the document itself, so no
// row orders its siblings' settlements; the project's copy lock does. Each settlement is held past
// its room lock until all three hold theirs, and past its reconciliation until the others have
// reconciled too or wait on the copy lock: without the lock all three would read their copy sources
// before any committed, and each would open an ask.
func TestThreeProjectCopiesOfARetractedAskSettlingAtOnceShareOneAsk(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = time.Hour
	shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	original := createProjectDocument(t, service.store, "# Original")
	seedServiceText(t, service, original, "Context\n\n"+shared)
	settleCurrentGeneration(t, service, original)
	var source string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1`, original).Scan(&source); err != nil {
		t.Fatalf("read the source ask: %v", err)
	}
	copies := make([]string, 3)
	for index := range copies {
		copies[index] = createProjectDocument(t, service.store, "# Copy")
		seedServiceText(t, service, copies[index], shared)
		settleCurrentGeneration(t, service, copies[index])
		requireCopiedStates(t, service, copies[index], `copied_from="`+source+`"`)
	}
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, original)
	if pending := pendingSettlements(t, service); pending != 3 {
		t.Fatalf("pending settlements after the retraction = %d, want the three copies'", pending)
	}

	generations := make([]uint64, len(copies))
	for index, copy := range copies {
		generations[index] = roomGeneration(t, service, copy)
	}
	service.settleSeams.afterSettleLock = settlementBarrier(t, service, len(copies))
	service.afterSettleReconcile = settlementBarrier(t, service, len(copies))
	var settling sync.WaitGroup
	for index, copy := range copies {
		settling.Go(func() { service.settleRoom(copy, generations[index]) })
	}
	settling.Wait()
	service.settleSeams.afterSettleLock, service.afterSettleReconcile = nil, nil

	open := openAsksUnder(t, service, "shared")
	shown := map[string]string{}
	for _, copy := range copies {
		shown[copy] = asAgentReadsIt(t, service, copy)
	}
	pending := pendingSettlements(t, service)
	if len(open) != 1 || pending != 0 || !sharesOneAsk(t, service, copies, open[0], shown) {
		t.Fatalf("open asks under shared = %v, pending settlements = %d, want one open ask on a copy that the other two name, none pending; copies:\n%v", open, pending, shown)
	}
}
