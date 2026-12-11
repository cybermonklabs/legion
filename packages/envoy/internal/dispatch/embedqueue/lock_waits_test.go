package embedqueue

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The coverage counts' registry row lifts only the session's default statement_timeout for a
// standalone take that waits and gives its transaction back the bound in force before
// (lockCounts, advisorystore's lockwait.go): the fold, the recount or the fill ahead holds the lock
// through its whole transaction (storetest.RequireLockWaitsPastTheRolesDefault). In production,
// countsTransaction embeds the same row behind its own explicit bound in one statement list
// (advisorystore.Take.Embed), so that lock waits under the counts transaction's bound.
func TestTheCoverageCountsLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the coverage counts (lockCounts)", Hold: lockCounts, Wait: lockCounts},
	})
}

// lockCounts takes the coverage counts' registry row alone to test its default-lift contract.
// Production countsTransaction embeds the same row behind its own bound in a statement list.
func lockCounts(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.LockSearchCoverageCounts().Exec(ctx, tx); err != nil {
		return fmt.Errorf("take the counts lock: %w", err)
	}
	return nil
}
