package goingrun

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A claim or renewal by an instance, and a create or renewal for a person, waits for the lock of
// that instance's or that person's runs past the role's default statement_timeout and gives its
// transaction back the bound in force before (store.ExecLockWait): another claim, create or
// renewal ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheGoingRunLocksWaitPastTheRolesDefault(t *testing.T) {
	instance := func(ctx context.Context, tx pgx.Tx) error { return lockInstanceRuns(ctx, tx, "instance-1") }
	person := func(ctx context.Context, tx pgx.Tx) error { return lockPersonRuns(ctx, tx, "alice") }
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "an instance's working runs (lockInstanceRuns)", Hold: instance, Wait: instance},
		{Name: "a person's runs (lockPersonRuns)", Hold: person, Wait: person},
	})
}
