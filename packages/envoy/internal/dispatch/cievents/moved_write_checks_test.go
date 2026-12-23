package cievents

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state the replay batch checks while the batch waits
// for its durable's key outside its transaction, and requires the answer the changed state calls
// for (storetest.RunCheckCase): another batch replays the parked row meanwhile, and the batch reads
// the due rows under the key and takes none.
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("store/C1", func(t *testing.T) {
		database := storetest.Open(t)
		pool := database.Pool
		fakeRowsTable(t, pool)
		applyCommitted(t, pool, NewRegistry(), deliveryRaw(t, fakeKind, applyEpoch, 7, "delivery-7", `{"object":"run-1"}`))
		replayer := NewReplayer(NewRegistry(orderingHandler(&handlerCalls{})), func(context.Context, contracts.Envelope) error { return nil })
		storetest.RunCheckCase(t, database, storetest.CheckCase{
			Row:  "store/C1",
			Form: "BeginHolding",
			Lock: storetest.HeldKey(DurableKey("dispatch-ci")),
			Write: func(ctx context.Context) string {
				outcome, err := replayer.Batch(ctx, pool, "dispatch-ci", time.Now())
				var parked int
				if readErr := pool.QueryRow(ctx, `select count(*) from ci_event_parked where stream_epoch = $1 and stream_seq = 7`, applyEpoch).Scan(&parked); readErr != nil {
					return fmt.Sprintf("err=%s parked=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
				}
				return fmt.Sprintf("err=%s rows=%d republished=%d parked=%d", storetest.CheckErr(err), outcome.Rows, outcome.Republished, parked)
			},
			Change: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `delete from ci_event_parked where stream_epoch = $1 and stream_seq = 7`, applyEpoch)
				return err
			},
			Want: "err=nil rows=0 republished=0 parked=0",
		})
	})
}
