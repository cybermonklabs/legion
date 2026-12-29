package processes

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A registration and a renewal wait for the registry's lock past the role's default
// statement_timeout and give their transaction back the bound in force before
// (store.ExecLockWait): another process's admission or renewal ahead holds the lock through its
// whole transaction (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheRegistrysLockWaitsPastTheRolesDefault(t *testing.T) {
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the registry (LockRegistry)", Hold: LockRegistry, Wait: LockRegistry},
	})
}
