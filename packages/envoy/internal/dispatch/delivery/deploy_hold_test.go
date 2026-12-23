package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The program lock of the deploy writes as the build before this one takes it, inside its
// transaction, and the statement this build's hold waits on before its transaction begins. The
// text is copied rather than built from this build's key, so a key that takes another lock than
// the deployed build's, or waits on another statement, fails here.
const (
	beforeDeployProgramLock = `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
	deployProgramHold       = `select pg_advisory_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
)

// heldDeployProgram is the program lock of repo's program held as the build before this one
// holds it, with the statement a deploy write of this build waits on behind it.
func heldDeployProgram(repo, program string) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, beforeDeployProgramLock, repo, program)
			return err
		},
		Statement: deployProgramHold,
		Writes:    "deploys",
	}
}

// advisoryLocksBut counts the advisory locks the backends of pool's database hold or wait for,
// leaving out those of holder.
func advisoryLocksBut(t *testing.T, pool *store.Pool, holder uint32) int {
	t.Helper()
	var locks int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_locks
		where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
			and pid <> $1`, holder).Scan(&locks); err != nil {
		t.Fatalf("read the advisory locks: %v", err)
	}
	return locks
}

// TestTheDeployWritesWaitForTheirProgramsLockOutsideTheirTransactions holds a program's deploy
// lock, as the build before this one takes it, past several session-level tries once a deploy
// write of that program queues behind it: the route's (RecordDeploy) and the delivery timeline's
// (RecordProductionDeploys, under the delivery id the intake hands it). Each write runs on a
// connection of its own, and every sample of that backend shows the hold's statement and no
// transaction older than one try (storetest.HoldPastTries): a write that begins first and takes
// the lock inside its transaction holds no transaction id for the wait, so only the transaction's
// age tells the two apart. Once the lock is given back each records as it does with no holder:
// the route's new deploy owes its events, and the timeline's deploy commits with its delivery's
// claim, so the same delivery seen again records nothing.
func TestTheDeployWritesWaitForTheirProgramsLockOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks storetest.HeldWaitTransactionBound, a wall-clock bound of
	// 2.25 s, over the 5.5 s HeldWaitSpan.
	type outcome struct {
		recorded int
		created  bool
		err      error
	}
	t.Run("route/RecordDeploy", func(t *testing.T) {
		pool, ctx := deliveryTestPool(t)
		writer, pid := oneConnectionPool(t, pool)
		deploy := routeDeploy("renderer", 1)
		got, samples := storetest.HoldPastTries(t, &store.Store{Pool: pool}, pid, heldDeployProgram(deploy.Repo, deploy.Program), func() outcome {
			_, created, err := RecordDeploy(context.Background(), writer, events.NewBroker(), deploy)
			return outcome{created: created, err: err}
		})
		samples.RequireOutside(t, deployProgramHold)
		if got.err != nil || !got.created {
			t.Fatalf("the route's deploy once the lock was released: created %t, %v; want a new deploy", got.created, got.err)
		}
		var owed int
		if err := pool.QueryRow(ctx, `select count(*) from deploys where program = 'renderer' and fanned_out_at is null`).Scan(&owed); err != nil || owed != 1 {
			t.Fatalf("%d deploys of the program owe their events, %v; want the new one", owed, err)
		}
	})
	t.Run("delivery-timeline/RecordProductionDeploys", func(t *testing.T) {
		pool, ctx := deliveryTestPool(t)
		settings := seedDeliverySettings(t, ctx, pool)
		base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
		if recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || recorded != 1 {
			t.Fatalf("the repository's first deploys: %d, %v; want 1", recorded, err)
		}
		seedDeployRun(t, ctx, pool, 200, base, base.Add(2*time.Hour), DeliveryJobConclusionSuccess)
		const delivery = "held-deploy-delivery"
		delivered := withDeliveryID(context.Background(), delivery)
		writer, pid := oneConnectionPool(t, pool)
		got, samples := storetest.HoldPastTries(t, &store.Store{Pool: pool}, pid, heldDeployProgram(settings.DeployRepo, "delivery"), func() outcome {
			recorded, err := RecordProductionDeploys(delivered, writer, events.NewBroker(), settings)
			return outcome{recorded: recorded, err: err}
		})
		samples.RequireOutside(t, deployProgramHold)
		if got.err != nil || got.recorded != 1 {
			t.Fatalf("the timeline's deploys once the lock was released: %d, %v; want run 200's", got.recorded, got.err)
		}
		var owed, claims int
		if err := pool.QueryRow(ctx, `select
			(select count(*) from deploys where run_id = 200 and fanned_out_at is null),
			(select count(*) from applied_deliveries where delivery_id = $1 and effect = $2)`, delivery, effectDeployRecorded).Scan(&owed, &claims); err != nil {
			t.Fatal(err)
		}
		if owed != 1 || claims != 1 {
			t.Fatalf("run 200's deploy owes its events %d times and the delivery's claim is stored %d times; want each once", owed, claims)
		}
		seedDeployRun(t, ctx, pool, 300, base, base.Add(3*time.Hour), DeliveryJobConclusionSuccess)
		if recorded, err := RecordProductionDeploys(delivered, pool, events.NewBroker(), settings); err != nil || recorded != 0 {
			t.Fatalf("the same delivery seen again recorded %d deploys, %v; want none, its claim committed with its deploy", recorded, err)
		}
	})
}

// TestEachDeployWriteWaitsAndWritesInTwoTransactions drives each deploy write once under
// contention that it outlasts (storetest.ContendedWrite): the build before this one holds the
// program's lock until a sample of pg_locks sees the write wait on it, and a SHARE lock on deploys
// holds the write's own insert until a sample sees that same backend ask for it. At the head the
// two requests carry different virtualtransactions - the wait ran outside the transaction that
// writes - and the write commits as it does with no holder: the route's new deploy, and the
// timeline's deploy with its delivery's claim.
func TestEachDeployWriteWaitsAndWritesInTwoTransactions(t *testing.T) {
	t.Parallel()
	t.Run("route/RecordDeploy", func(t *testing.T) {
		pool, ctx := deliveryTestPool(t)
		deploy := routeDeploy("renderer", 1)
		err, transactions := storetest.ContendedWrite(t, &store.Store{Pool: pool}, heldDeployProgram(deploy.Repo, deploy.Program), func() error {
			_, created, err := RecordDeploy(context.Background(), pool, events.NewBroker(), deploy)
			if err == nil && !created {
				err = errors.New("the deploy was not recorded")
			}
			return err
		})
		transactions.RequireSeparate(t)
		if err != nil {
			t.Fatalf("the route's deploy under contention: %v", err)
		}
		var stored int
		if err := pool.QueryRow(ctx, `select count(*) from deploys where program = 'renderer' and commit_sha = $1`, deploy.Commit).Scan(&stored); err != nil || stored != 1 {
			t.Fatalf("%d deploys of the commit stored, %v; want the one the route recorded", stored, err)
		}
	})
	t.Run("delivery-timeline/RecordProductionDeploys", func(t *testing.T) {
		pool, ctx := deliveryTestPool(t)
		settings := seedDeliverySettings(t, ctx, pool)
		base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
		const delivery = "contended-deploy-delivery"
		delivered := withDeliveryID(context.Background(), delivery)
		err, transactions := storetest.ContendedWrite(t, &store.Store{Pool: pool}, heldDeployProgram(settings.DeployRepo, "delivery"), func() error {
			recorded, err := RecordProductionDeploys(delivered, pool, events.NewBroker(), settings)
			if err == nil && recorded != 1 {
				err = fmt.Errorf("recorded %d deploys, want run 100's", recorded)
			}
			return err
		})
		transactions.RequireSeparate(t)
		if err != nil {
			t.Fatalf("the timeline's deploys under contention: %v", err)
		}
		var deploys, claims int
		if err := pool.QueryRow(ctx, `select
			(select count(*) from deploys where source = 'delivery_run' and run_id = 100),
			(select count(*) from applied_deliveries where delivery_id = $1 and effect = $2)`, delivery, effectDeployRecorded).Scan(&deploys, &claims); err != nil {
			t.Fatal(err)
		}
		if deploys != 1 || claims != 1 {
			t.Fatalf("run 100's deploy is stored %d times and the delivery's claim %d times; want each once", deploys, claims)
		}
	})
}

// TestACancelledDeployWriteLeavesNoLockAndGivesItsConnectionBack cancels a deploy write while it
// waits for its program's lock, which the build before this one holds, and requires the write to
// answer the cancellation, the database to hold no advisory lock but the holder's, and the write's
// one connection to be back in its pool: once the holder lets go, the same write on that pool of
// one connection records the deploy, which the cancelled write did not.
func TestACancelledDeployWriteLeavesNoLockAndGivesItsConnectionBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ready func(t *testing.T, ctx context.Context, pool *store.Pool) (program string, write func(context.Context, *store.Pool) error)
	}{
		{"route/RecordDeploy", func(t *testing.T, ctx context.Context, pool *store.Pool) (string, func(context.Context, *store.Pool) error) {
			return "renderer", func(ctx context.Context, writer *store.Pool) error {
				_, created, err := RecordDeploy(ctx, writer, events.NewBroker(), routeDeploy("renderer", 1))
				if err == nil && !created {
					return errors.New("the deploy was not recorded")
				}
				return err
			}
		}},
		{"delivery-timeline/RecordProductionDeploys", func(t *testing.T, ctx context.Context, pool *store.Pool) (string, func(context.Context, *store.Pool) error) {
			settings := seedDeliverySettings(t, ctx, pool)
			base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
			seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
			return "delivery", func(ctx context.Context, writer *store.Pool) error {
				recorded, err := RecordProductionDeploys(ctx, writer, events.NewBroker(), settings)
				if err == nil && recorded != 1 {
					return fmt.Errorf("recorded %d deploys, want run 100's", recorded)
				}
				return err
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			program, write := row.ready(t, ctx, pool)
			writer, pid := oneConnectionPool(t, pool)
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(ctx, beforeDeployProgramLock, "acme/widgets", program); err != nil {
				t.Fatalf("hold the program's lock as the build before this one takes it: %v", err)
			}
			var holderPID uint32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}

			waiting, cancel := context.WithCancel(context.Background())
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- write(waiting, writer) }()
			if early, wasEarly := storetest.WaitForQueuedBehind(t, holder, pid, answered); wasEarly {
				t.Fatalf("the deploy write answered %v before it queued behind the held lock", early)
			}
			cancel()
			if err := testwait.Receive(t, "the cancelled deploy write to answer", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the cancelled deploy write answered %v, want context.Canceled", err)
			}
			testwait.Until(t, "no advisory lock but the holder's, and the write's connection back in its pool", func() (string, bool) {
				locks, acquired := advisoryLocksBut(t, pool, holderPID), writer.Stat().AcquiredConns()
				return fmt.Sprintf("%d advisory locks besides the holder's, %d acquired connections", locks, acquired), locks == 0 && acquired == 0
			})
			var deploys int
			if err := pool.QueryRow(ctx, `select count(*) from deploys where program = $1`, program).Scan(&deploys); err != nil || deploys != 0 {
				t.Fatalf("the cancelled write left %d deploys of %s, %v; want none", deploys, program, err)
			}

			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- write(context.Background(), writer) }()
			if err := testwait.Receive(t, "the same write on the pool of one connection once the lock was let go", done); err != nil {
				t.Fatalf("the write after the cancelled one: %v", err)
			}
		})
	}
}
