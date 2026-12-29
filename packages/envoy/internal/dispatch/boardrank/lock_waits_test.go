package boardrank

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each board rank lock that waits does so past the role's default statement_timeout and gives its
// transaction back the bound in force before (store.ExecLockWait): another move or create of the
// project, or the move that met a contended key, holds it through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheBoardRankLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	project := func(ctx context.Context, tx pgx.Tx) error { return Lock(ctx, tx, "WAIT") }
	key := distinctKeys(t, database, "WAIT")[0]
	contended := func(ctx context.Context, tx pgx.Tx) error { return lockKey(ctx, tx, key) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a project's board rank (Lock)", Hold: project, Wait: project},
		{Name: "a contended board rank key, waited for alone (WaitKey's lockKey)", Hold: project, Wait: contended},
		{Name: "the renumber key, shared by a rank write (LockRankWrite)", Hold: TryRenumber, Wait: LockRankWrite},
	})
}
