package mergebotstore

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// Each lock a staging write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before, as every registry take that waits does
// (advisorystore's lockwait.go): another start of the same repository, or a delivery head write of
// the same pull requests, holds it to its commit (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheStagingLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	starts := func(ctx context.Context, tx pgx.Tx) error {
		_, err := advisorystore.LockMergeBotStagingStart("example/wait").Exec(ctx, tx)
		return err
	}
	pulls := func(ctx context.Context, tx pgx.Tx) error {
		_, err := advisorystore.LockPullRequestLinkReads("example/wait", []int64{7, 8}).Exec(ctx, tx)
		return err
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a repository's staging starts (advisorystore.LockMergeBotStagingStart)", Hold: starts, Wait: starts},
		{Name: "a staging half's pull requests (advisorystore.LockPullRequestLinkReads)", Hold: pulls, Wait: pulls},
	})
}
