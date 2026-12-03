package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock a delivery request writer takes waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait,
// store.QueueLockWait): the deploy, the group write, the drain or the intake line ahead holds it
// to its commit (storetest.RequireLockWaitsPastTheRolesDefault).
func TestTheDeliveryWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	database := storetest.Open(t)
	deploys := func(ctx context.Context, tx pgx.Tx) error { return lockDeployRepository(ctx, tx, "example/wait") }
	changes := func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		queueLockChanges(batch)
		return tx.SendBatch(ctx, batch).Close()
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a repository's deploys (lockDeployRepository)", Hold: deploys, Wait: deploys},
		{Name: "the session groups (lockSessionGroups)", Hold: lockSessionGroups, Wait: lockSessionGroups},
		{Name: "the change log (queueLockChanges)", Hold: changes, Wait: changes},
	})
}
