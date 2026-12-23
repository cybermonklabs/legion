package prioritystore

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state the create of a priority checks while the
// create waits for the rank allocation lock outside its transaction, as api's create holds it
// before it begins, and requires the answer the changed state calls for
// (storetest.RunCheckCase): another create appends "first" last meanwhile, and "second" reads the
// order under the lock and takes a key after it.
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("store/PS1", func(t *testing.T) {
		database := storetest.Open(t)
		pool := database.Pool
		at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		create := func(ctx context.Context, tx pgx.Tx, id string) error {
			key, err := RankAt(ctx, tx, id)
			if err != nil {
				return err
			}
			return Create(ctx, tx, id, Attributes{Title: id, Rank: key}, alice, at)
		}
		storetest.RunCheckCase(t, database, storetest.CheckCase{
			Row:  "store/PS1",
			Form: "BeginHolding",
			Lock: storetest.HeldKey(RankAllocationKey()),
			Write: func(ctx context.Context) string {
				err := func() error {
					tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(RankAllocationKey()))
					if err != nil {
						return err
					}
					defer func() { _ = tx.Rollback(ctx) }()
					if err := create(ctx, tx, "second"); err != nil {
						return err
					}
					return tx.Commit(ctx)
				}()
				first, _, firstErr := Read(ctx, pool, "first")
				second, _, secondErr := Read(ctx, pool, "second")
				if firstErr != nil || secondErr != nil {
					return fmt.Sprintf("err=%s read=%s,%s", storetest.CheckErr(err), storetest.CheckErr(firstErr), storetest.CheckErr(secondErr))
				}
				return fmt.Sprintf("err=%s after=%t", storetest.CheckErr(err), second.Attributes.Rank > first.Attributes.Rank)
			},
			Change: func(ctx context.Context, tx pgx.Tx) error { return create(ctx, tx, "first") },
			Want:   "err=nil after=true",
		})
	})
}
