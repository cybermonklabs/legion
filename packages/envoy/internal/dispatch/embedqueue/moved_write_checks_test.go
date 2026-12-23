package embedqueue

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// checkedSpan is how long a counts transaction's wait is sampled before its state changes: the
// wait gives up at countsLockTimeout, a second, before a whole lock try.
const checkedSpan = 300 * time.Millisecond

// TestMovedWritesKeepTheirChecks changes the state each counts transaction checks while the
// transaction waits for the counts lock outside it, and requires the answer the changed state calls
// for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, while it samples the wait.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []struct {
		row  string
		make func(t *testing.T, database *store.Store) storetest.CheckCase
	}{
		{"store/E1", foldCheck},
		{"store/E2", reconcileCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			database := storetest.Open(t)
			storetest.RunCheckCase(t, database, check.make(t, database))
		})
	}
}

// foldCheck: a fold waits for the counts lock, whose holder, another process's fold, folds the
// one delta meanwhile. The fold's statement reads the deltas under the lock and adds none twice.
func foldCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	if _, err := database.Pool.Exec(context.Background(), `
		insert into search_coverage_deltas (kind, model, matched, dead, items) values ('checked', 'm', true, false, 5)`); err != nil {
		t.Fatalf("seed a delta: %v", err)
	}
	return storetest.CheckCase{
		Row:  "store/E1",
		Form: "BeginHolding",
		Lock: heldCounts,
		Span: checkedSpan,
		Write: func(ctx context.Context) string {
			err := CountsDeps{Store: database}.fold(ctx)
			var items, deltas int64
			if readErr := database.Pool.QueryRow(ctx, `
				select coalesce((select items from search_coverage_counts where kind = 'checked' and model = 'm' and matched and not dead), 0),
					(select count(*) from search_coverage_deltas)`).Scan(&items, &deltas); readErr != nil {
				return fmt.Sprintf("err=%s items=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s items=%d deltas=%d", storetest.CheckErr(err), items, deltas)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, foldDeltas)
			return err
		},
		Want: "err=nil items=5 deltas=0",
	}
}

// reconcileCheck: the final reconciliation of a fill, as recountGroups makes it, takes its tables
// and finds the counts lock held, and waits for the lock outside its transaction while its holder,
// another process's fill, records the fill done meanwhile. The reconciliation's mark reads the fill
// row in the transaction it begins again and keeps the other fill's mark.
func reconcileCheck(_ *testing.T, database *store.Store) storetest.CheckCase {
	return storetest.CheckCase{
		Row:  "store/E2",
		Form: "countsTransaction",
		Lock: heldCounts,
		Span: checkedSpan,
		Write: func(ctx context.Context) string {
			err := countsTransaction(ctx, clock.Real(), time.Now().Add(time.Minute), database, reconcileLocking, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, reconcileWindowParts, windowCoverageKinds); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, reconcileRowParts, rowPartKinds); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, markFilled)
				return err
			})
			var done string
			if readErr := database.Pool.QueryRow(ctx, `select coalesce((select to_char(done_at at time zone 'UTC', 'YYYY-MM-DD') from search_coverage_filled), 'none')`).Scan(&done); readErr != nil {
				return fmt.Sprintf("err=%s done=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s done=%s", storetest.CheckErr(err), done)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into search_coverage_filled (done_at) values ('2026-01-01T00:00:00Z')`)
			return err
		},
		Want: "err=nil done=2026-01-01",
	}
}
