package legion

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A write of Legion observations waits for the observations' lock past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.QueueLockWait): another write of observations ahead holds the lock to its commit
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheObservationsLockWaitsPastTheRolesDefault(t *testing.T) {
	observations := func(ctx context.Context, tx pgx.Tx) error {
		batch := &store.LockBatch{}
		QueueLockObservations(batch)
		return store.SendBatch(ctx, tx, batch)
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the Legion observations (QueueLockObservations)", Hold: observations, Wait: observations},
	})
}
