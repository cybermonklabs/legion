//go:build testhooks

package pgmigrate

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldAnswer struct {
	answered chan (<-chan struct{})
	stop     *tracedStop
	release  func()
}

func holdTheFirstGiveWayAnswer(t *testing.T, url string, locking Locking) (Locking, heldAnswer) {
	t.Helper()
	forwarder := startForwarder(t, url)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	forwarder.route(config)
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	held := heldAnswer{answered: make(chan (<-chan struct{}), 1), release: forwarder.releaseResponses}
	config.Tracer = &cuttingReadings{onStart: func(_ context.Context, n int32) {
		if n == 1 {
			held.answered <- forwarder.holdResponses()
		}
	}}
	locking.WatchConn = func(ctx context.Context) (*pgx.Conn, func(), error) {
		conn, err := pgx.ConnectConfig(ctx, config)
		return conn, nil, err
	}
	var stopDecided watchOption
	held.stop, stopDecided = newTracedStop()
	locking.watchOptions = append(locking.watchOptions, stopDecided)
	return locking, held
}

func (h heldAnswer) await(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the answer to the watch's first give-way reading to reach the forwarder", testwait.Receive(t, "the watch's first give-way reading", h.answered))
}

func (h heldAnswer) releaseAfterTheStop(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the first lock's watch to begin its stop", h.stop.decided)
	h.release()
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the cancel's WARN line goes to
func TestTheWatchLogsACancelWhoseRowComesAfterItsStop(t *testing.T) {
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication, giveWayKey)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	locking, held := holdTheFirstGiveWayAnswer(t, url, Locking{GiveWayTo: giveWayApplication, GiveWayKey: giveWayKey, Clock: fake, Deadline: giveUp(t)})
	applied := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return locking.Exec(ctx, tx, alterT(), nil)
	})
	interval := watchInterval(locking.firstLockTimeout())
	fake.AwaitArmedAt(t, "the first lock's first watch tick", start.Add(interval))
	awaitTheRunnerBehind(t, ctx, connect(t, ctx, url), runner.PgConn().PID(), pid)
	fake.Advance(interval)
	held.await(t)
	requireCancelled(t, ended)
	held.releaseAfterTheStop(t)
	if err := testwait.Receive(t, "Exec to return", applied); err != nil {
		t.Fatalf("Exec = %v, want nil: the lock watch cancels the build that holds t", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireOneGiveWayLine(t, records, alterT().Name, "s_c", "t", pid)
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the cancel's WARN line goes to
func TestTheWatchLogsACancelWhoseRowComesAfterTheCut(t *testing.T) {
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication, giveWayKey)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	const budget = time.Second
	locking, held := holdTheFirstGiveWayAnswer(t, url, Locking{GiveWayTo: giveWayApplication, GiveWayKey: giveWayKey, RetryBudget: budget, Clock: fake, Deadline: giveUp(t)}.ForRun())
	applied := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return locking.Exec(ctx, tx, alterT(), nil)
	})
	interval := watchInterval(locking.firstLockTimeout())
	fake.AwaitArmedAt(t, "the first lock's first watch tick", start.Add(interval))
	fake.AwaitArmedAt(t, "the attempt's cut", start.Add(budget))
	awaitTheRunnerBehind(t, ctx, connect(t, ctx, url), runner.PgConn().PID(), pid)
	fake.Advance(interval)
	held.await(t)
	requireCancelled(t, ended)
	fake.Advance(budget - interval)
	held.releaseAfterTheStop(t)
	if err := testwait.Receive(t, "Exec to return", applied); err != nil {
		t.Fatalf("Exec = %v, want nil: the lock watch cancels the build that holds t", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireOneGiveWayLine(t, records, alterT().Name, "s_c", "t", pid)
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the cancel's WARN line goes to
func TestTheWatchLogsAGiveWayCancelFromACuttingReadingAfterItsStop(t *testing.T) {
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication, giveWayKey)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	const budget = time.Millisecond
	locking, held := holdTheFirstGiveWayAnswer(t, url, Locking{GiveWayTo: giveWayApplication, GiveWayKey: giveWayKey, RetryBudget: budget, Clock: fake, Deadline: giveUp(t)}.ForRun())
	applied := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return locking.Exec(ctx, tx, alterT(), nil)
	})
	fake.AwaitArmedAt(t, "the attempt's cut before the first watch tick", start.Add(budget))
	awaitTheRunnerBehind(t, ctx, connect(t, ctx, url), runner.PgConn().PID(), pid)
	fake.Advance(budget)
	held.await(t)
	requireCancelled(t, ended)
	held.releaseAfterTheStop(t)
	if err := testwait.Receive(t, "Exec to return after its cutting reading gives way", applied); err != nil {
		t.Fatalf("Exec = %v, want nil: the cutting reading cancels only the build blocking its first lock", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireOneGiveWayLine(t, records, alterT().Name, "s_c", "t", pid)
}

//nolint:paralleltest // which backend Postgres picks as the deadlock's victim depends on whose deadlock_timeout check runs first, and other tests' load on the server would change that order
func TestATransactionalAttemptThatDeadlocksWithTheJobIsTriedAgain(t *testing.T) {
	type shape struct {
		name, sql, jHolds, waitedOn, jThen string
		bound                              func(Locking) time.Duration
	}
	for _, at := range []shape{
		{"first lock", "alter table a add column x int; alter table t add column y int",
			"lock table t in share update exclusive mode", "t", "lock table a in share update exclusive mode", Locking.firstLockTimeout},
		{"statement", "alter table t add column y int; insert into a values (1)",
			"lock table a in share mode", "a", "lock table t in share update exclusive mode", Locking.timeout},
	} {
		for _, row := range []struct {
			application string
			gaveWay     bool
		}{
			{giveWayApplication, true},
			{"other", false},
		} {
			t.Run(at.name+"/"+row.application, func(t *testing.T) {
				ctx := context.Background()
				url := testpg.URL(t)
				admin := connect(t, ctx, url)
				if _, err := admin.Exec(ctx, "create table a (c int); create table t (c int)"); err != nil {
					t.Fatal(err)
				}
				j := applicationSession(t, ctx, url, row.application, giveWayKey)
				slowDeadlockCheck(t, ctx, j)
				jTx, err := j.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = jTx.Rollback(context.Background()) })
				if _, err := jTx.Exec(ctx, at.jHolds); err != nil {
					t.Fatal(err)
				}
				runner := connect(t, ctx, url)
				runnerPID, jPID := runner.PgConn().PID(), j.PgConn().PID()
				migration := Migration{Version: 2, Name: "0002_two.up.sql", SQL: at.sql}
				locking := Locking{GiveWayTo: giveWayApplication, GiveWayKey: giveWayKey, Deadline: giveUp(t)}.ForRun()
				var watchStopped <-chan struct{}
				locking.watchOptions = append(locking.watchOptions, func(w *watch) {
					stopped := make(chan struct{})
					watchStopped = stopped
					w.stopDecided = func() { close(stopped) }
				})
				locking.WatchConn = func(ctx context.Context) (*pgx.Conn, func(), error) {
					select {
					case <-watchStopped:
					case <-ctx.Done():
						return nil, nil, ctx.Err()
					}
					conn, err := pgx.Connect(ctx, url)
					return conn, nil, err
				}
				fake := clocktest.New(time.Unix(0, 0).UTC())
				retry := locking
				retry.Clock = clocktest.WithNow(fake, time.Now)
				var attempts []error
				done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
					return retry.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
						tx, err := runner.Begin(ctx)
						if err != nil {
							return err
						}
						defer func() { _ = tx.Rollback(context.Background()) }()
						err = locking.Exec(ctx, tx, migration, nil)
						if err == nil {
							err = tx.Commit(ctx)
						}
						attempts = append(attempts, err)
						return err
					})
				})
				testwait.Until(t, "the attempt to wait for a lock on "+at.waitedOn, func() (bool, bool) {
					var waits bool
					if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'relation'
						and relation = $2::regclass and database = (select oid from pg_database where datname = current_database()))`, runnerPID, at.waitedOn).Scan(&waits); err != nil {
						t.Fatal(err)
					}
					return waits, waits
				})
				jLocked := goUntilCleanup(t, ctx, func(ctx context.Context) error {
					_, err := jTx.Exec(ctx, at.jThen)
					return err
				})
				if err := testwait.Receive(t, "J's second lock", jLocked); err != nil {
					t.Fatalf("J's second lock = %v, want it granted once the runner's attempt has ended", err)
				}
				if err := jTx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				awaitRetryPause(t, fake, done, "the pause after the lost deadlock", fake.Now().Add(LockTimeoutRetryPause))
				fake.Advance(LockTimeoutRetryPause)
				err = testwait.Receive(t, "the run to return", done)
				if gaveWay := requireRetriedAfterDeadlock(t, err, attempts, jPID, row.gaveWay); gaveWay != nil && gaveWay.Timeout != at.bound(locking) {
					t.Fatalf("the first attempt's *GiveWayDeadlockError has the bound %v, want the %s's, %v", gaveWay.Timeout, at.name, at.bound(locking))
				}
			})
		}
	}
}
