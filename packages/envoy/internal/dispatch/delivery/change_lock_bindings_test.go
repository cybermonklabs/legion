package delivery

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func changeLockBindingIdentity(t *testing.T, ctx context.Context, tx pgx.Tx, wantObject int) {
	t.Helper()
	var held int
	if err := tx.QueryRow(ctx, `select count(*) from pg_catalog.pg_locks
		where pid = pg_backend_pid() and locktype = 'advisory' and granted
		  and classid = 6900 and objid::pg_catalog.int8 = $1::pg_catalog.int8 and objsubid = 2`, wantObject).Scan(&held); err != nil || held != 1 {
		t.Fatalf("the participant holds %d copies of advisory identity (6900, %d), %v; want one", held, wantObject, err)
	}
}

func TestChangeLogParticipantsKeepTheEarlierWriterExcluded(t *testing.T) {
	t.Parallel()
	for _, shadowed := range []bool{false, true} {
		t.Run(fmt.Sprintf("public-advisory=%t", shadowed), func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			wantObject := 0
			if shadowed {
				pool = shadowChangeLockPool(t, ctx, pool)
				wantObject = 1
			}
			participants := []struct {
				name string
				run  deliveryBindingOperation
			}{
				{
					name: "early group lock",
					run: func(ctx context.Context, tx pgx.Tx) error {
						batch := &store.LockBatch{}
						queueLockChanges(batch)
						return store.SendBatch(ctx, tx, batch)
					},
				},
				{
					name: "direct log",
					run:  deliveryBindingSQL(`select delivery_change_log('settings', null, null, null, null, null)`),
				},
				{
					name: "pending drain",
					run: func(ctx context.Context, tx pgx.Tx) error {
						var moved int64
						if err := tx.QueryRow(ctx, `select delivery_changes_drain(250)`).Scan(&moved); err != nil {
							return err
						}
						if moved != 1 {
							return fmt.Errorf("drained %d pending changes, want one", moved)
						}
						return nil
					},
				},
			}
			for _, participant := range participants {
				for _, currentFirst := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/current-first=%t", participant.name, currentFirst), func(t *testing.T) {
						ctx, cancel := context.WithCancel(ctx)
						defer cancel()
						clearPending(t, ctx, pool)
						recordPending(t, ctx, pool, "BINDING", 1)
						before := latestChange(t, ctx, pool)
						holder := beginDeliveryBinding(t, pool)
						waitPool, pid := oneConnectionPool(t, pool)
						waiter := beginDeliveryBinding(t, waitPool)
						hold := deliveryBindingSQL(`select pg_advisory_xact_lock(6900, 0)`)
						wait := participant.run
						if currentFirst {
							hold, wait = wait, hold
						}
						if err := hold(ctx, holder); err != nil {
							t.Fatal(err)
						}
						changeLockBindingIdentity(t, ctx, holder, wantObject)
						done := make(chan error, 1)
						exited := make(chan struct{})
						go func() {
							defer close(exited)
							done <- wait(ctx, waiter)
						}()
						defer func() {
							cancel()
							_ = holder.Rollback(context.Background())
							<-exited
							_ = waiter.Rollback(context.Background())
						}()
						if err, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
							t.Fatalf("%s answered %v while the earlier participant remains", participant.name, err)
						}
						requireChangeLockWaiter(t, ctx, holder, pid)
						if err := holder.Commit(ctx); err != nil {
							t.Fatal(err)
						}
						if err := testwait.Receive(t, participant.name+" after the earlier holder releases", done); err != nil {
							t.Fatal(err)
						}
						changeLockBindingIdentity(t, ctx, waiter, wantObject)
						if err := waiter.Commit(ctx); err != nil {
							t.Fatal(err)
						}
						changes := changesAfter(t, ctx, pool, before)
						switch participant.name {
						case "early group lock":
							if len(changes) != 0 {
								t.Fatalf("the early lock alone logged %+v, want no changes", changes)
							}
						case "direct log":
							if len(changes) != 1 || changes[0].Kind != ChangeKindSettings {
								t.Fatalf("the direct log wrote %+v, want one settings change", changes)
							}
						case "pending drain":
							if len(changes) != 1 || changes[0].Kind != ChangeKindIssueFacts || changes[0].Ref != "BINDING-1" {
								t.Fatalf("the drain wrote %+v, want BINDING-1 once", changes)
							}
						}
					})
				}
			}
		})
	}
}
