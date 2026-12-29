package delivery

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func holdDeployRollStatement(t *testing.T, gate *storetest.StatementGate) (<-chan struct{}, func()) {
	t.Helper()
	arrived, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, "insert into deploys") }, func(ctx context.Context, _ *pgx.Conn) {
		close(arrived)
		select {
		case <-held:
		case <-ctx.Done():
		}
	})
	return arrived, release
}

func TestDeployWritersAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct{ oldProgram, newProgram string }{
		{"renderer", "renderer"}, {"delivery", "delivery"},
		{"renderer", "worker"}, {"renderer", "delivery"}, {"delivery", "worker"},
	} {
		for _, oldFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s-%s/preceding-first=%t", pair.oldProgram, pair.newProgram, oldFirst), func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				t.Logf("preceding release %s", deployOwnerPreviousRelease)
				settings := seedDeliverySettings(t, ctx, pool)
				seedDeployProjectOwners(t, pool)
				base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
				seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
				var after int64
				if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&after); err != nil {
					t.Fatal(err)
				}
				first, firstPID := oneConnectionPool(t, pool)
				second, secondPID := oneConnectionPool(t, pool)
				gate := storetest.NewStatementGate()
				first = storetest.Traced(t, first, gate, nil)
				if err := first.QueryRow(ctx, `select pg_backend_pid()`).Scan(&firstPID); err != nil {
					t.Fatal(err)
				}
				arrived, release := holdDeployRollStatement(t, gate)
				sameProgram := pair.oldProgram == pair.newProgram
				call := func(caller *store.Pool, old bool, want bool) error {
					program := pair.newProgram
					if old {
						program = pair.oldProgram
					}
					if program == "delivery" {
						var count int
						var err error
						if old {
							count, err = recordProductionDeploysBeforeOwnerFirst(ctx, caller, events.NewBroker(), settings)
						} else {
							count, err = RecordProductionDeploys(ctx, caller, events.NewBroker(), settings)
						}
						expected := 0
						if want {
							expected = 1
						}
						if err == nil && count != expected {
							err = fmt.Errorf("recorded %d production deploys, want %d", count, expected)
						}
						return err
					}
					var created bool
					var err error
					if old {
						_, created, err = recordDeployBeforeOwnerFirst(ctx, caller, events.NewBroker(), routeDeploy(program, 1))
					} else {
						_, created, err = RecordDeploy(ctx, caller, events.NewBroker(), routeDeploy(program, 1))
					}
					if err == nil && created != want {
						err = fmt.Errorf("%s created=%t, want %t", program, created, want)
					}
					return err
				}
				firstAnswer, secondAnswer := make(chan error, 1), make(chan error, 1)
				go func() { firstAnswer <- call(first, oldFirst, true) }()
				testwait.Receive(t, "the first build's pre-insert window", arrived)
				go func() { secondAnswer <- call(second, !oldFirst, !sameProgram) }()
				secondResult, returned := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: pool}, firstPID, secondPID, secondAnswer)
				if sameProgram {
					if returned {
						t.Fatalf("the second build escaped the shared deploy-program key: %v", secondResult)
					}
					if held, err := storetest.HoldsTransactionID(ctx, &store.Store{Pool: pool}, secondPID); err != nil || held {
						t.Fatalf("second build waited with a transaction id: %t, %v", held, err)
					}
				} else if returned != oldFirst {
					t.Fatalf("second program returned=%t, preceding-first=%t, error=%v", returned, oldFirst, secondResult)
				}
				release()
				if err := testwait.Receive(t, "the first build's completed deploy", firstAnswer); err != nil {
					t.Fatal(err)
				}
				if !returned {
					secondResult = testwait.Receive(t, "the second build's completed deploy", secondAnswer)
				}
				if secondResult != nil {
					t.Fatal(secondResult)
				}
				oldDeploy, err := currentDeploy(ctx, pool, deliveryRepo, pair.oldProgram)
				if err != nil || oldDeploy.ID == 0 {
					t.Fatalf("preceding deploy = %+v, %v", oldDeploy, err)
				}
				if sameProgram {
					requireDeployProjectEvents(t, pool, after, oldDeploy)
					return
				}
				newDeploy, err := currentDeploy(ctx, pool, deliveryRepo, pair.newProgram)
				if err != nil || newDeploy.ID == 0 {
					t.Fatalf("successor deploy = %+v, %v", newDeploy, err)
				}
				requireDeployProjectEvents(t, pool, after, oldDeploy, newDeploy)
			})
		}
	}
}
