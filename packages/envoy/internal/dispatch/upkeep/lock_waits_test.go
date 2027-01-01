package upkeep

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// Search upkeep's batch, reconcile, activation and gate turn-off wait for the tables
// and the rows they lock past the role's default statement_timeout and give their transaction
// back the bound in force before (store.ExecLockWait): a writer ahead holds a table, a removal of
// the older upkeep holds the switch, or another transaction holds the state row or an item's
// vector row, through its whole transaction.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheUpkeepsLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into embeddings (kind, id, text_snapshot, content_hash)
		values ('comment', 'LOCK-1', 'Held.', 'h1')`); err != nil {
		t.Fatalf("seed a vector row: %v", err)
	}
	held := func(sql string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql)
			return err
		}
	}
	vectors := func(ctx context.Context, tx pgx.Tx) error {
		return lockReconcileVectors(ctx, tx, []string{"comment"}, []string{"LOCK-1"})
	}
	older := func(ctx context.Context, tx pgx.Tx) error {
		_, err := HoldKeptTriggers(ctx, tx)
		return err
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the batch's input tables (lockInputs)", Hold: held(`lock table handoffs in access exclusive mode`), Wait: lockInputs},
		{Name: "a reconcile's issues (lockReconcileIssues)", Hold: held(`lock table issues in access exclusive mode`), Wait: lockReconcileIssues},
		{Name: "a reconcile's vectors (lockReconcileEmbeddings)", Hold: held(`lock table embeddings in access exclusive mode`), Wait: lockReconcileEmbeddings},
		{Name: "a reconcile's vector rows (lockReconcileVectors)", Hold: held(`select from embeddings where (kind, id) = ('comment', 'LOCK-1') for update`), Wait: vectors},
		{Name: "the upkeep state row (lockState)", Hold: lockState, Wait: lockState},
		{Name: "the older upkeep's switch (HoldKeptTriggers)", Hold: held(`lock table search_upkeep_switched in exclusive mode`), Wait: older},
	})
}
