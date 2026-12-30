//go:build testhooks

package issues_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestPlannedBlockerDeliveryStaysOffUntilDeliveryWritesTakeTheDependencyLock is a tripwire. While
// issue_planned_blocker_delivery_enabled() answers false (migration 20261227025657), a checked
// admission judges each blocker by its done status alone (issue_unmet_blockers), and a status write
// that can close or reopen an issue takes the dependency locks the admission holds. No write of a
// blocker's delivery evidence (its pull request heads, bindings, plan slots, finalizations) takes
// them. Once the planned rule is on, such a write can unmeet a blocker between a checked
// admission's read of it and the admission's commit, so the migration that turns it on must come
// with those locks.
func TestPlannedBlockerDeliveryStaysOffUntilDeliveryWritesTakeTheDependencyLock(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	var enabled bool
	if err := database.Pool.QueryRow(t.Context(), `select issue_planned_blocker_delivery_enabled()`).Scan(&enabled); err != nil {
		t.Fatalf("read issue_planned_blocker_delivery_enabled(): %v", err)
	}
	if enabled {
		t.Fatal("issue_planned_blocker_delivery_enabled() answers true on a migrated database, so a checked admission reads " +
			"delivery evidence that no delivery write locks. Re-derive .git-local-outside/delivery-evidence-locks.unapplied.diff " +
			"for the planned rule and land it with its race test, " +
			"TestAnOpenPullRequestOfAMetBlockerStoredDuringACheckedAdmissionWaitsForTheAdmission, before the planned rule is on.")
	}
}
