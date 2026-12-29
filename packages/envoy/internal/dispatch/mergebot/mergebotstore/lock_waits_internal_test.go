package mergebotstore

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// Each lock a staging write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before (store.ExecLockWait): another start of
// the same repository, or a delivery head write of the same pull requests, holds it to its commit
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheStagingLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	starts := func(ctx context.Context, tx pgx.Tx) error { return lockStagingStarts(ctx, tx, "example/wait") }
	pulls := func(ctx context.Context, tx pgx.Tx) error {
		return lockStagingPullRequests(ctx, tx, "example/wait", []int64{7, 8})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a repository's staging starts (lockStagingStarts)", Hold: starts, Wait: starts},
		{Name: "a staging half's pull requests (lockStagingPullRequests)", Hold: pulls, Wait: pulls},
	})
}
