package githubapp

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// An admission's lock of its key's count waits for the admission ahead of it past the role's
// default statement_timeout, and gives its transaction back the bound in force before
// (store.ExecLockWait): the lock_timeout the admission sets is its only bound
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheRepairCountLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	count := func(ctx context.Context, tx pgx.Tx) error { return lockRepairCount(ctx, tx, 4242) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a key's count (lockRepairCount)", Hold: count, Wait: count},
	})
}
