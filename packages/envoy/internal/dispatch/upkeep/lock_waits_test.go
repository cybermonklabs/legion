package upkeep_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

// The worker's lock of the state row and a batch's lock of the counts' input relations wait for
// their holder past the role's default statement_timeout and give their transaction back the
// bound in force before (store.ExecLockWait): a writer of the state row ahead holds it through its
// whole transaction, and so does a truncate or a migration ahead its relations
// (storetest.RequireLockWaitsPastTheRolesDefault). The relations' holder takes one of them, the
// last the lock names, as a truncate does.
func TestTheSearchUpkeepLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	truncating := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `lock table handoffs in access exclusive mode`)
		return err
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the state row (lockState)", Hold: upkeep.LockState, Wait: upkeep.LockState},
		{Name: "the counts' input relations (lockInputs)", Hold: truncating, Wait: upkeep.LockInputs},
	})
}
