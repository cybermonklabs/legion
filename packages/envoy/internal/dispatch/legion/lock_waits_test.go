package legion

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A write of Legion observations waits for the observations' lock past the role's default
// statement_timeout and gives its transaction back the bound in force before, as every registry
// take that waits does (advisorystore's lockwait.go): another write of observations ahead holds
// the lock to its commit (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheObservationsLockWaitsPastTheRolesDefault(t *testing.T) {
	observations := func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		var locks advisorystore.Batch
		QueueLockObservations(batch, &locks)
		return locks.Send(ctx, tx, batch).Close()
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the Legion observations (QueueLockObservations)", Hold: observations, Wait: observations},
	})
}
