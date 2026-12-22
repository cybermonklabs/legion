package cievents

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A batch's lock of the check runs it applies waits for a run's row past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.ExecLockWait): a batch ahead that shares the run holds its row through its whole apply
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheCheckRunLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	run := newTestRun(9301)
	insertRun(t, database.Pool, run, 1)
	rows := func(ctx context.Context, tx pgx.Tx) error { return lockCheckRunRows(ctx, tx, []int64{run.id}) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a batch's check runs (lockCheckRunRows)", Hold: rows, Wait: rows},
	})
}
