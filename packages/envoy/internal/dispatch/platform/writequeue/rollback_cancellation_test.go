package writequeue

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

func TestCommitsRollbackHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	storetest.LinkRows(t, func(t *testing.T, frozen bool) {
		t.Parallel()
		var ran []int
		storetest.CancelAtRollback(t, frozen, func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
			createProbe(t, database)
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
			writes := New(tx, Hooks{})
			refused := &refusal{"the callback's refusal"}
			queueAll(t, writes, probeStep(1, &ran), refusingStep(refused), probeStep(2, &ran))
			handed = true
			return storetest.CancelledTransaction{
				Call: func() error {
					defer func() { _ = tx.Rollback(ctx) }()
					defer writes.Discard()
					return writes.Commit(ctx)
				},
				Refused: func(err error) bool { return err == error(refused) },
				Pool:    through.Pool.Stat,
				Visible: func(t *testing.T) string {
					t.Helper()
					if got := probedSteps(t, database); len(got) != 0 {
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
