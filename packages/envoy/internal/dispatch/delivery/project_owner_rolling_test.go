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

const deployOwnerPreviousRelease = "5d31354332e46caf706d01c6787d93132781d175"

func TestRecordDeployAcrossSupportedBuildsPreservesItsOutcome(t *testing.T) {
	t.Parallel()
	for _, arrival := range []string{"preceding-first", "successor-first"} {
		t.Run(arrival, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			seedDeployProjectOwners(t, pool)
			var after int64
			if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			preceding, precedingPID := oneConnectionPool(t, pool)
			successor, successorPID := oneConnectionPool(t, pool)
			first, second := preceding, successor
			firstPID, secondPID := precedingPID, successorPID
			if arrival == "successor-first" {
				first, second = successor, preceding
				firstPID, secondPID = successorPID, precedingPID
			}
			gate := storetest.NewStatementGate()
			first = storetest.Traced(t, first, gate, nil)
			if err := first.QueryRow(ctx, `select pg_backend_pid()`).Scan(&firstPID); err != nil {
				t.Fatal(err)
			}
			arrived, release := holdDeployRollStatement(t, gate, "insert into deploys")
			call := func(pool *store.Pool, old bool) error {
				var created bool
				var err error
				if old {
					_, created, err = recordDeployBeforeOwnerFirst(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
				} else {
					_, created, err = RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
				}
				if err == nil && created != (pool == first) {
					return fmt.Errorf("created=%t, want %t", created, pool == first)
				}
				return err
			}
			firstAnswer, secondAnswer := make(chan error, 1), make(chan error, 1)
			go func() { firstAnswer <- call(first, arrival == "preceding-first") }()
			testwait.Receive(t, "the first build to hold the deploy-program key", arrived)
			go func() { secondAnswer <- call(second, arrival == "successor-first") }()
			if answer, early := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: pool}, firstPID, secondPID, secondAnswer); early {
				t.Fatalf("the second build escaped the shared deploy-program key: %v", answer)
			}
			if held, err := storetest.HoldsTransactionID(ctx, &store.Store{Pool: pool}, secondPID); err != nil || held {
				t.Fatalf("second build waited with a transaction id: %t, %v", held, err)
			}
			release()
			for _, answer := range []<-chan error{firstAnswer, secondAnswer} {
				if err := testwait.Receive(t, "the supported build's serialized deploy", answer); err != nil {
					t.Fatal(err)
				}
			}
			current, err := currentDeploy(ctx, pool, deliveryRepo, "renderer")
			if err != nil || current.Commit != routeDeploy("renderer", 1).Commit {
				t.Fatalf("stored deploy = %+v, %v", current, err)
			}
			requireDeployProjectEvents(t, pool, after, current)
			t.Logf("preceding release %s; baseline e69a507f7053bbce2291d1360eba99829a97312d; %s; operation backends %d and %d", deployOwnerPreviousRelease, arrival, firstPID, secondPID)
		})
	}
}

func holdDeployRollStatement(t *testing.T, gate *storetest.StatementGate, statement string) (<-chan struct{}, func()) {
	t.Helper()
	arrived, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, statement) }, func(ctx context.Context, _ *pgx.Conn) {
		close(arrived)
		select {
		case <-held:
		case <-ctx.Done():
		}
	})
	return arrived, release
}

func TestRecordProductionDeploysAcrossSupportedBuildsPreservesItsOutcome(t *testing.T) {
	t.Parallel()
	for _, arrival := range []string{"preceding-first", "successor-first"} {
		t.Run(arrival, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			seedDeployProjectOwners(t, pool)
			base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
			seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
			var after int64
			if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			preceding, precedingPID := oneConnectionPool(t, pool)
			successor, successorPID := oneConnectionPool(t, pool)
			first, second := preceding, successor
			firstPID, secondPID := precedingPID, successorPID
			if arrival == "successor-first" {
				first, second = successor, preceding
				firstPID, secondPID = successorPID, precedingPID
			}
			gate := storetest.NewStatementGate()
			first = storetest.Traced(t, first, gate, nil)
			if err := first.QueryRow(ctx, `select pg_backend_pid()`).Scan(&firstPID); err != nil {
				t.Fatal(err)
			}
			arrived, release := holdDeployRollStatement(t, gate, "insert into deploys")
			call := func(pool *store.Pool, old bool) error {
				var count int
				var err error
				if old {
					count, err = recordProductionDeploysBeforeOwnerFirst(ctx, pool, events.NewBroker(), settings)
				} else {
					count, err = RecordProductionDeploys(ctx, pool, events.NewBroker(), settings)
				}
				want := 0
				if pool == first {
					want = 1
				}
				if err == nil && count != want {
					err = fmt.Errorf("recorded=%d, want %d", count, want)
				}
				return err
			}
			firstAnswer, secondAnswer := make(chan error, 1), make(chan error, 1)
			go func() { firstAnswer <- call(first, arrival == "preceding-first") }()
			testwait.Receive(t, "the first production recorder to hold its program key", arrived)
			go func() { secondAnswer <- call(second, arrival == "successor-first") }()
			if answer, early := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: pool}, firstPID, secondPID, secondAnswer); early {
				t.Fatalf("the second production recorder escaped the shared program key: %v", answer)
			}
			if held, err := storetest.HoldsTransactionID(ctx, &store.Store{Pool: pool}, secondPID); err != nil || held {
				t.Fatalf("second production recorder waited with a transaction id: %t, %v", held, err)
			}
			release()
			for _, answer := range []<-chan error{firstAnswer, secondAnswer} {
				if err := testwait.Receive(t, "the supported build's serialized production pass", answer); err != nil {
					t.Fatal(err)
				}
			}
			current, err := currentDeploy(ctx, pool, deliveryRepo, "delivery")
			if err != nil || current.Commit != fmt.Sprintf("%040d", 100) {
				t.Fatalf("stored production deploy = %+v, %v", current, err)
			}
			requireDeployProjectEvents(t, pool, after, current)
			t.Logf("preceding release %s; %s; program-serialized production backends %d and %d", deployOwnerPreviousRelease, arrival, firstPID, secondPID)
		})
	}
}

func TestDifferentDeployProgramsAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct {
		name       string
		oldProgram string
		newProgram string
	}{
		{"route-route", "renderer", "worker"},
		{"route-production", "renderer", "delivery"},
		{"production-route", "delivery", "worker"},
	} {
		for _, arrival := range []string{"preceding-first", "successor-first"} {
			t.Run(pair.name+"/"+arrival, func(t *testing.T) {
				pool, ctx := deliveryTestPool(t)
				settings := seedDeliverySettings(t, ctx, pool)
				seedDeployProjectOwners(t, pool)
				base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
				seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
				var after int64
				if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&after); err != nil {
					t.Fatal(err)
				}
				preceding, precedingPID := oneConnectionPool(t, pool)
				successor, successorPID := oneConnectionPool(t, pool)
				first, second := preceding, successor
				firstPID, secondPID := precedingPID, successorPID
				if arrival == "successor-first" {
					first, second = successor, preceding
					firstPID, secondPID = successorPID, precedingPID
				}
				gate := storetest.NewStatementGate()
				first = storetest.Traced(t, first, gate, nil)
				if err := first.QueryRow(ctx, `select pg_backend_pid()`).Scan(&firstPID); err != nil {
					t.Fatal(err)
				}
				arrived, release := holdDeployRollStatement(t, gate, "insert into deploys")
				call := func(pool *store.Pool, old bool) error {
					program := pair.newProgram
					if old {
						program = pair.oldProgram
					}
					if program == "delivery" {
						var count int
						var err error
						if old {
							count, err = recordProductionDeploysBeforeOwnerFirst(ctx, pool, events.NewBroker(), settings)
						} else {
							count, err = RecordProductionDeploys(ctx, pool, events.NewBroker(), settings)
						}
						if err == nil && count != 1 {
							err = fmt.Errorf("recorded %d production deploys, want 1", count)
						}
						return err
					}
					var created bool
					var err error
					if old {
						_, created, err = recordDeployBeforeOwnerFirst(ctx, pool, events.NewBroker(), routeDeploy(program, 1))
					} else {
						_, created, err = RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy(program, 1))
					}
					if err == nil && !created {
						err = fmt.Errorf("the %s deploy was not created", program)
					}
					return err
				}
				firstAnswer, secondAnswer := make(chan error, 1), make(chan error, 1)
				go func() { firstAnswer <- call(first, arrival == "preceding-first") }()
				testwait.Receive(t, "the first program's pre-insert window", arrived)
				go func() { secondAnswer <- call(second, arrival == "successor-first") }()
				secondResult, returned := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: pool}, firstPID, secondPID, secondAnswer)
				if arrival == "preceding-first" && !returned {
					t.Fatal("different programs serialize before the preceding build has taken its project owners")
				}
				if arrival == "successor-first" && returned {
					t.Fatalf("the preceding build did not wait for the successor's project owners: %v", secondResult)
				}
				release()
				if err := testwait.Receive(t, "the first program's completed deploy", firstAnswer); err != nil {
					t.Fatal(err)
				}
				if !returned {
					secondResult = testwait.Receive(t, "the second program's completed deploy", secondAnswer)
				}
				if secondResult != nil {
					t.Fatal(secondResult)
				}
				oldDeploy, err := currentDeploy(ctx, pool, deliveryRepo, pair.oldProgram)
				if err != nil || oldDeploy.ID == 0 {
					t.Fatalf("preceding deploy = %+v, %v", oldDeploy, err)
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
