//go:build testhooks

package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Window C, settlement. After an agent's edit, a settlement takes the document's lock; Bob's edit
// then reaches the room and its observer is held before it classifies anything (afterSettleLock,
// beforeObserveUpdate), so the settlement finds nothing pending, records the head without Bob's
// update, and renders the room with his edit in it.
func TestStoredOrderSettlementOverAnUnstoredEdit(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, agent."}}, storedOrderAgent, nil); err != nil {
		t.Fatalf("agent's edit: %v", err)
	}
	var release func()
	service.settleSeams.afterSettleLock = onFirst(artifactID, func() {
		release = holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))
	})
	before := latestVersionNumber(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	service.settleSeams.afterSettleLock = nil
	if release == nil {
		t.Fatal("the settlement never reached its lock")
	}
	release()
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Fatalf("latest version = %d, want the settlement's version %d", after, before+1)
	}
	assertStoredOrder(t, service, artifactID)
}
