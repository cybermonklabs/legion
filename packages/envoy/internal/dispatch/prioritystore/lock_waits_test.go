package prioritystore

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A move of the priority order waits for the rank allocation's lock past the role's default
// statement_timeout and gives its transaction back the bound in force before, as every take of
// the advisory lock registry that waits does (advisorystore's lockwait.go):
// the move ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
func TestTheRankAllocationsLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the priority order (lockRankAllocation)", Hold: lockRankAllocation, Wait: lockRankAllocation},
	})
}
