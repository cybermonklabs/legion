package embedqueue

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A fold, a recount or a fill waits for the coverage counts' lock past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait):
// the one ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault). In production the counts transaction sets its
// own bound first (countsTransaction), which the wait keeps.
func TestTheCoverageCountsLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the coverage counts (lockCounts)", Hold: lockCounts, Wait: lockCounts},
	})
}

// A store's relation locks and row locks and an upkeep repair's relation locks wait for their
// holder past the role's default statement_timeout and give their transaction back the bound in
// force before (store.QueueLockWait, store.ExecLockWait): a truncate or a migration ahead holds
// the relations through its whole transaction, and a writer of the same item ahead its vector row
// (storetest.RequireLockWaitsPastTheRolesDefault). A relations' holder takes one of them, as a
// truncate does. The repair, given no window, takes its relations and finds no activation to
// repair under.
func TestTheQueuesLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	database := storetest.Open(t)
	seedIssue(t, database, "WAIT", "WAIT-1", "A held title")
	row := pendingRow{kind: issueKind, id: "WAIT-1", contentHash: contentHashOf(t, database, issueKind, "WAIT-1")}
	holding := func(statement string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, statement)
			return err
		}
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{
			Name: "a store's relations (lockItems)",
			Hold: holding(`lock table artifact_versions in access exclusive mode`),
			Wait: func(ctx context.Context, tx pgx.Tx) error { return lockItems(ctx, tx, nil) },
		},
		{
			Name: "a store's vector row (lockStore)",
			Hold: holding(`select from embeddings where kind = 'issue' and id = 'WAIT-1' for update`),
			Wait: func(ctx context.Context, tx pgx.Tx) error {
				_, _, _, err := lockStore(ctx, tx, []pendingRow{row})
				return err
			},
		},
		{
			Name: "an upkeep repair's relations (repairUpkeepWindowAges)",
			Hold: holding(`lock table handoffs in access exclusive mode`),
			Wait: func(ctx context.Context, tx pgx.Tx) error { return repairUpkeepWindowAges(ctx, tx, nil, time.Time{}) },
		},
	})
}
