package processes

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A registration and a renewal wait for the registry's lock past the role's default
// statement_timeout and give their transaction back the bound in force before, as every take of
// the advisory lock registry that waits does (advisorystore's lockwait.go): another process's
// admission or renewal ahead holds the lock through its whole transaction. An admission waits the
// same way for its own process's row behind a transaction that holds that row (lockInstanceRow)
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheRegistrysLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	instance := uuid.NewString()
	if _, err := database.Pool.Exec(context.Background(), `insert into server_processes (instance, dashboard_build, commit, signing_keys, owner_lock_protocol)
		values ($1, 'lock-wait-build', 'lock-wait-commit', '{shared-key}', $2)`, instance, store.OwnerLockProtocol); err != nil {
		t.Fatalf("register the process whose row the admission locks: %v", err)
	}
	row := func(ctx context.Context, tx pgx.Tx) error { return lockInstanceRow(ctx, tx, instance) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the registry (LockRegistry)", Hold: LockRegistry, Wait: LockRegistry},
		{Name: "the admitted process's own row (lockInstanceRow)", Hold: row, Wait: row},
	})
}
