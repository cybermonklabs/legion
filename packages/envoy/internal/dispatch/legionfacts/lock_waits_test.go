package legionfacts

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A write of a page of the Legion facts waits for the cursors' table lock past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.ExecLockWait): the write ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
func TestTheCursorsLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the Legion facts' cursors (lockCursors)", Hold: lockCursors, Wait: lockCursors},
	})
}
