package embedqueue

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A fold or a recount waits for the coverage counts' lock past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait):
// the one ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault). In production the counts transaction sets its
// own bound first (countsTransaction), which the wait keeps.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheCoverageCountsLockWaitsPastTheRolesDefault(t *testing.T) {
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the coverage counts (lockCounts)", Hold: lockCounts, Wait: lockCounts},
	})
}
