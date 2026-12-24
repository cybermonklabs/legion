package ratelimit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A GitHub GraphQL lane's slot waits past the role's default statement_timeout (store.ExecLockWait):
// another process's read for the same installation and lane holds the slot's session lock for its
// whole query, which can run past that default. The role's default is
// storetest.LockWaitRoleDefault on a store whose connections open after it, a transaction holds
// the slot's key, and a take of the slot, warmed once on the lane's connection, queues behind it;
// the holder lets go storetest.LockWaitPastTheDefault later, and the take answers nil.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheGraphQLSlotWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	lanes := NewGraphQLLanes(slow.Pool, store.Budget{})
	t.Cleanup(lanes.Close)
	warm, err := lanes.TakeGraphQLSlot(ctx, 1, false)
	if err != nil {
		t.Fatalf("take the slot once with no holder: %v", err)
	}
	warm()

	holder, err := slow.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the slot's key: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(`+graphQLSlotSQLKey+`)`, int64(1), false); err != nil {
		t.Fatalf("hold the slot's key: %v", err)
	}
	taken := make(chan error, 1)
	go func() {
		release, err := lanes.TakeGraphQLSlot(ctx, 1, false)
		if err == nil {
			release()
		}
		taken <- err
	}()
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the transaction that holds the slot's key, want the take's", waiting)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the slot's key go: %v", err)
	}
	if err := testwait.Receive(t, "the slot's take to answer once the holder let go", taken); err != nil {
		t.Fatalf("the slot's take answered %v after waiting %s past the role's default of %s, want nil: the take lifts the session's default statement_timeout",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
}
