package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestLedgerRollbackHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	storetest.LinkRows(t, func(t *testing.T, frozen bool) {
		t.Parallel()
		var ran []int
		storetest.CancelAtRollback(t, frozen, func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
			service := newTestServiceOn(t, database)
			queueProbe(t, service)
			ctx := poolguard.WithTransactionTracking(caller)
			tx, err := through.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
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
					defer func() { _ = tx.Rollback(ctx) }()
					defer ledger.Discard()
					return ledger.Commit(ctx)
				},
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
