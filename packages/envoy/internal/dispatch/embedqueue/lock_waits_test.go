package embedqueue

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A fold or a recount waits for the coverage counts' lock past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait):
// the one ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault). In production the counts transaction sets its
// own bound first (countsTransaction), which the wait keeps.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheCoverageCountsLockWaitsPastTheRolesDefault(t *testing.T) {
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the coverage counts (lockCounts)", Hold: lockCounts, Wait: lockCounts},
	})
}

// The queue's store, retry and repair wait for the tables and the rows they lock past the role's
// default statement_timeout and give their transaction back the bound in force before
// (store.ExecLockWait, store.QueueLockWait): a writer ahead holds a table, or another store holds
// an item's vector or queue row, through its whole transaction. The upkeep recount's lock of its
// input tables waits the same way, under the counts transaction's own bound in production.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheQueuesLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'LOCK-1', 'Held.', 'h1')`)
	mustExec(t, database.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash) values ('comment', 'LOCK-1', 'Held.', 'h1')`)
	exclusive := func(table string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `lock table `+table+` in access exclusive mode`)
			return err
		}
	}
	kinds, ids, hashes := []string{"comment"}, []string{"LOCK-1"}, []string{"h1"}
	tables := func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockItems(ctx, tx, nil); !errors.Is(err, errNoRowFree) {
			return err
		}
		return nil
	}
	vectors := func(ctx context.Context, tx pgx.Tx) error { return lockVectorRows(ctx, tx, kinds, ids) }
	queued := func(ctx context.Context, tx pgx.Tx) error { return lockQueuedRows(ctx, tx, kinds, ids, hashes) }
	items := func(ctx context.Context, tx pgx.Tx) error { return lockQueueItemRows(ctx, tx, kinds, ids) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the queue's input tables (lockItems)", Hold: exclusive("issues"), Wait: tables},
		{Name: "the queue's own tables (lockItems)", Hold: exclusive("embedding_queue"), Wait: tables},
		{Name: "an item's vector row (lockVectorRows)", Hold: vectors, Wait: vectors},
		{Name: "an item's queue row (lockQueuedRows)", Hold: queued, Wait: queued},
		{Name: "an item's queue row for a repair (lockQueueItemRows)", Hold: items, Wait: items},
		{Name: "the upkeep recount's input tables (lockRecountInputs)", Hold: exclusive("handoffs"), Wait: lockRecountInputs},
	})
}
