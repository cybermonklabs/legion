package processes

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A registration and a renewal wait for the registry's lock past the role's default
// statement_timeout and give their transaction back the bound in force before, as every take of
// the advisory lock registry that waits does (advisorystore's lockwait.go): another process's
// admission or renewal ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
func TestTheRegistrysLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the registry (lockRegistry)", Hold: lockRegistry, Wait: lockRegistry},
	})
}
