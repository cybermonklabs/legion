//go:build testhooks

package projects_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
func TestTheInFlightIndexHoldsTheStatusesInFlight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	plan, raw := explaintest.AnalyzedPlan(t, ctx, database.Pool, `select i.key from issues i
		where i.closed_at is null and i.status in (`+store.QuoteLiterals(issues.PriorityInFlightStatusesForTest)+`)`)
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Index == "issues_in_flight_projects" {
			return
		}
	}
	t.Errorf("the read of the open issues in flight under the conditions the priorities read writes does not read issues_in_flight_projects, so its predicate is not those conditions:\n%s", raw)
}
