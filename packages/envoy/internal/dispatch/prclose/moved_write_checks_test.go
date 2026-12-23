package prclose

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state the close's record checks while the record
// waits for its issue's owner lock outside its transaction, and requires the answer the changed
// state calls for (storetest.RunCheckCase): the pass has closed the pull request at GitHub, and
// the issue's writer drops the close attempt meanwhile, so the record's guard finds it dropped and
// records no close and no event.
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("store/P1", func(t *testing.T) {
		r := newRulesRig(t)
		key := r.seedClose(1, "done", r.now)
		closing, releaseClose := r.pauseClose()
		defer releaseClose()
		passed := r.startClosePass(t, closing)
		storetest.RunCheckCase(t, &store.Store{Pool: r.pool}, storetest.CheckCase{
			Row:  "store/P1",
			Form: "BeginHolding",
			Lock: storetest.HeldOwner(store.IssueOwner(key), store.OwnerHoldStatement),
			Write: func(ctx context.Context) string {
				releaseClose()
				err := <-passed
				var closed, events int
				if readErr := r.pool.QueryRow(ctx, `
					select (select count(closed_at) from pull_request_closes where repo = $1 and number = 1),
						(select count(*) from events where issue_key = $2 and type = 'issue.pull_request_closed')`,
					testRepo, key).Scan(&closed, &events); readErr != nil {
					return fmt.Sprintf("err=%s closed=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
				}
				return fmt.Sprintf("err=%s closed=%d events=%d", storetest.CheckErr(err), closed, events)
			},
			Change: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update pull_request_closes set dropped_at = now() where repo = $1 and number = 1`, testRepo)
				return err
			},
			Want: "err=nil closed=0 events=0",
		})
	})
}
