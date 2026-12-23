package cireconcile

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks runs the CI reconcile's write under the head lock beside a head
// write of acme/widgets#7 that takes the same lock and moves the head, and requires the answer the
// held lock calls for (storetest.RunCheckCase with a contender): the reconcile waits for the lock
// outside any transaction, checks under it that head-7 is still the open head, and holds the lock
// through its write, so the head write behind it moves the head only once the write has read it.
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("store/CR1", func(t *testing.T) {
		database, r, head := headTryCase(t, `null, null, null`)
		key := refs.PullRequestHeadKey(head.repo, int64(head.number))
		storetest.RunCheckCase(t, database, storetest.CheckCase{
			Row:  "store/CR1",
			Form: "HoldPullRequestHead",
			Lock: storetest.HeldWaitLock{
				Take: func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, key.Xact, key.Args...)
					return err
				},
				Statement: key.Session,
			},
			Write: func(ctx context.Context) string {
				atWrite := "none"
				wrote, err := r.writeUnderHeadLock(ctx, head.repo, head.number, head.sha, func(q rowQuerier) (bool, error) {
					return r.stillCurrent(ctx, q, head)
				}, func() {
					if readErr := database.Pool.QueryRow(ctx, `select head_sha from pull_request_heads where repo = $1 and number = $2`, head.repo, head.number).Scan(&atWrite); readErr != nil {
						atWrite = storetest.CheckErr(readErr)
					}
				})
				return fmt.Sprintf("err=%s wrote=%t head-at-write=%s", storetest.CheckErr(err), wrote, atWrite)
			},
			Contend: func(ctx context.Context) error {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update pull_request_heads set head_sha = 'head-8' where repo = $1 and number = $2`, head.repo, head.number); err != nil {
					return err
				}
				return tx.Commit(ctx)
			},
			Want: "err=nil wrote=true head-at-write=head-7",
		})
	})
}
