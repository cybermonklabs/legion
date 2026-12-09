package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestLedgerRollbackHonorsCallerCancellation ends a route's context at the entry of the rollback
// of a ledger's write phase that a callback refused, before pgx sends it (storetest.StatementGate),
// with the route's transaction open and holding the probe row its first step wrote. The row runs
// with the store's link frozen at the rollback (storetest.LinkedStore), as a database that stops
// answering while a shutdown waits for the route, and with it carrying bytes, as a row of
// storetest.CancelAtRollback. A rollback on a context the caller cannot end waits at the freeze
// until the test ends, so the frozen row fails at the shared wait, and the carrying row fails on
// how the rollback ended: the database answers it, where the caller's cancellation must end it
// unsent.
func TestLedgerRollbackHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	storetest.LinkRows(t, "", func(t *testing.T, frozen bool) {
		// The callbacks that ran, written on the call's goroutine before it answers, and read once
		// it has.
		var ran []int
		storetest.CancelAtRollback(t, frozen, func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
			service := newTestServiceOn(t, database)
			queueProbe(t, service)
			// The context a route's transaction is opened on, which the route table marks for the
			// pool's nested-acquire check.
			ctx := store.WithTransactionTracking(caller)
			tx, err := through.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			// The call ends the transaction; where the row fails before the transaction is handed
			// to it, this does.
			handed := false
			testcleanup.Add(t, func() {
				if !handed {
					_ = tx.Rollback(context.Background())
				}
			})
			_, ledger := service.Join(ctx, tx)
			refused := &ErrInvalidOp{Field: "probe", Reason: "the callback's refusal"}
			for _, step := range []WriteStep{probeStep(1, &ran), refusingStep(refused), probeStep(2, &ran)} {
				if err := ledger.Queue(step); err != nil {
					t.Fatalf("queue: %v", err)
				}
			}
			handed = true
			return storetest.CancelledTransaction{
				Call: func() error {
					// As a route ends its transaction and its ledger once it has committed through it.
					defer func() { _ = tx.Rollback(ctx) }()
					defer ledger.Discard()
					return ledger.Commit(ctx)
				},
				// The callback's typed error, unchanged.
				Refused: func(err error) bool { return err == error(refused) },
				Pool:    through.Pool.Stat,
				Visible: func(t *testing.T) string {
					t.Helper()
					if got := probedSteps(t, service); len(got) != 0 {
						return fmt.Sprintf("the write phase's rows %v", got)
					}
					return ""
				},
			}
		})
		if !slices.Equal(ran, []int{1}) {
			t.Fatalf("callbacks that ran: %v, want only the one before the refusal", ran)
		}
	})
}
