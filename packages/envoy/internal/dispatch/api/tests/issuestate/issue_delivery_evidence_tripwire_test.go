//go:build testhooks

package issuestate_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// TestPlannedBlockerDeliveryNeedsNoLockOfACheckedAdmission is a tripwire on the switch of the
// planned rule. A checked admission stays right with the rule on: it reads its links and its
// blockers' delivery facts in one statement with no VOLATILE function
// (store.TestTheUnmetBlockersAreJudgedInOneSnapshot), so a delivery write that commits beside it
// has the result of one that commits after it.
func TestPlannedBlockerDeliveryNeedsNoLockOfACheckedAdmission(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	var enabled bool
	if err := database.Pool.QueryRow(t.Context(), `select issue_planned_blocker_delivery_enabled()`).Scan(&enabled); err != nil {
		t.Fatalf("read issue_planned_blocker_delivery_enabled(): %v", err)
	}
	if enabled {
		t.Fatal("issue_planned_blocker_delivery_enabled() answers true on a migrated database. A checked admission needs no lock " +
			"for that: it judges links and delivery facts in one statement with no VOLATILE function " +
			"(store.TestTheUnmetBlockersAreJudgedInOneSnapshot). The reads at a past time judge a blocker by its status, and no " +
			"record gives what it had delivered by then, so they must leave out eligible and unmet_blockers from now on. Check that " +
			"the deployment removed its deploy-only starts, then change this test.")
	}
}
