package embedqueue

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A fold, a recount or a fill waits for the coverage counts' lock past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait):
// the one ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault). In production the counts transaction sets its
// own bound first (countsTransaction), which the wait keeps.
func TestTheCoverageCountsLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the coverage counts (lockCounts)", Hold: lockCounts, Wait: lockCounts},
	})
}
