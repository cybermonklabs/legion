package goingrun

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheGoingRunLocksWaitPastTheRolesDefault(t *testing.T) {
	instance := func(ctx context.Context, tx pgx.Tx) error { return lockInstanceRuns(ctx, tx, "instance-1") }
	person := func(ctx context.Context, tx pgx.Tx) error { return lockPersonRuns(ctx, tx, "alice") }
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "an instance's working runs (lockInstanceRuns)", Hold: instance, Wait: instance},
		{Name: "a person's runs (lockPersonRuns)", Hold: person, Wait: person},
	})
}
