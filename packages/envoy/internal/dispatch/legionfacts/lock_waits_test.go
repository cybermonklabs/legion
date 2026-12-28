package legionfacts

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A write of a page of the Legion facts waits for the cursors' table lock past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.ExecLockWait): the write ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheCursorsLockWaitsPastTheRolesDefault(t *testing.T) {
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the Legion facts' cursors (lockCursors)", Hold: lockCursors, Wait: lockCursors},
	})
}
