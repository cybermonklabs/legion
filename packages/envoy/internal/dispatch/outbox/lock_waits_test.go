package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The cutoff's writers wait for the message ID state row past the role's default
// statement_timeout and give their transaction back the bound in force before
// (store.ExecLockWait): an agreement or a revert ahead holds the row through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheMessageIDStateLockWaitsPastTheRolesDefault(t *testing.T) {
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the message ID state (lockMessageIDState)", Hold: lockMessageIDState, Wait: lockMessageIDState},
	})
}
