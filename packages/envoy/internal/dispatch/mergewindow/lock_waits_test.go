package mergewindow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A reservation of an installation's post budget waits for the budget's lock past the role's
// default statement_timeout and gives its transaction back the bound in force before, as every
// take of the advisory lock registry that waits does (advisorystore's lockwait.go): another
// reservation for that installation ahead, by this process or another replica, holds the lock
// through its whole transaction (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheMergeWindowsPostBudgetLockWaitsPastTheRolesDefault(t *testing.T) {
	budget := func(ctx context.Context, tx pgx.Tx) error { return lockPostBudget(ctx, tx, "installation:1") }
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "an installation's post budget (lockPostBudget)", Hold: budget, Wait: budget},
	})
}
