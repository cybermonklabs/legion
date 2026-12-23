package mergewindow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state each moved write of the merge window checks
// while the write waits for its lock outside its transaction, and requires the answer the changed
// state calls for (storetest.RunCheckCase). The window's lost create (holdLostCreate) waits for
// nothing outside its transaction, so it has no case: a refused try ends it with an error.
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("store/M1", func(t *testing.T) {
		const installation = "installation-checked"
		database := storetest.Open(t)
		storetest.RunCheckCase(t, database, storetest.CheckCase{
			Row:  "store/M1",
			Form: "BeginHolding",
			Lock: storetest.HeldKey(postBudgetKey(installation)),
			Write: func(ctx context.Context) string {
				id, due, err := ReserveCheckWrite(ctx, database.Pool, installation)
				var attempts int
				if readErr := database.Pool.QueryRow(ctx, `select count(*) from merge_window_post_attempts where installation = $1`, installation).Scan(&attempts); readErr != nil {
					return fmt.Sprintf("err=%s attempts=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
				}
				return fmt.Sprintf("err=%s reserved=%t due=%t attempts=%d", storetest.CheckErr(err), id != 0, !due.IsZero(), attempts)
			},
			// Another writer of the installation's checks spends its whole minute meanwhile.
			Change: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `insert into merge_window_post_attempts (installation, attempted_at)
					select $1, clock_timestamp() from generate_series(1, $2)`, installation, PostsPerMinute)
				return err
			},
			Want: fmt.Sprintf("err=nil reserved=false due=true attempts=%d", PostsPerMinute),
		})
	})
}
