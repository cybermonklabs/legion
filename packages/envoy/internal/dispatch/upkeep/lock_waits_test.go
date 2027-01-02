package upkeep

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Search upkeep's batch and activation wait for the tables and the row they lock past the role's
// default statement_timeout and give their transaction back the bound in force before
// (store.ExecLockWait): a writer ahead holds a table, or another transaction holds the state row,
// through its whole transaction.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheUpkeepsLockWaitsPastTheRolesDefault(t *testing.T) {
	held := func(sql string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql)
			return err
		}
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the batch's input tables (lockInputs)", Hold: held(`lock table handoffs in access exclusive mode`), Wait: lockInputs},
		{Name: "the upkeep state row (lockState)", Hold: lockState, Wait: lockState},
	})
}
