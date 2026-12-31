package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

const giveWayApplication = "test-give-way"

const giveWayKey int64 = -9055101

func alterT() Migration {
	return Migration{Version: 2, Name: "0002_alter.up.sql", SQL: "alter table t add column d int"}
}

func applicationSession(t *testing.T, ctx context.Context, url, application string, keys ...int64) *pgx.Conn {
	t.Helper()
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "select set_config('application_name', $1, false)", application); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if _, err := conn.Exec(ctx, "select pg_advisory_lock($1)", key); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

func awaitHoldingTBehind(t *testing.T, ctx context.Context, admin *pgx.Conn, pid, holder uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("session %d to hold SHARE UPDATE EXCLUSIVE on t and wait on a virtualxid of session %d", pid, holder), func() (bool, bool) {
		var holds bool
		if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and granted and locktype = 'relation'
				and relation = 't'::regclass and mode = 'ShareUpdateExclusiveLock'
				and database = (select oid from pg_database where datname = current_database()))
			and exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'virtualxid')
			and $2::int = any(pg_blocking_pids($1))`, pid, holder).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		return holds, holds
	})
}

func buildHoldingT(t *testing.T, ctx context.Context, url, application string, keys ...int64) (pid uint32, ended <-chan error) {
	t.Helper()
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, `create table t (c int); insert into t select generate_series(1, 10);
		create index t_other on t (c); create table u (c int); insert into u values (1)`); err != nil {
		t.Fatal(err)
	}
	holderConn := connect(t, ctx, url)
	holder, err := holderConn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "select c from u limit 1"); err != nil {
		t.Fatal(err)
	}
	s := applicationSession(t, ctx, url, application, keys...)
	ended = goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := s.Exec(ctx, "create index concurrently s_c on t (c)")
		return err
	})
	pid = s.PgConn().PID()
	awaitHoldingTBehind(t, ctx, admin, pid, holderConn.PgConn().PID())
	return pid, ended
}

func requireCancelled(t *testing.T, ended <-chan error) {
	t.Helper()
	err := testwait.Receive(t, "S's statement to end", ended)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
		t.Fatalf("S's statement = %v, want SQLSTATE %s: the lock watch cancels it", err, pgerrcode.QueryCanceled)
	}
}

func requireStillBuilding(t *testing.T, ctx context.Context, conn *pgx.Conn, pid uint32, ended <-chan error) {
	t.Helper()
	select {
	case err := <-ended:
		t.Fatalf("S's build returned (%v), want it still running", err)
	default:
	}
	var building bool
	if err := conn.QueryRow(ctx, `select exists(select 1 from pg_stat_progress_create_index where pid = $1
		and datid = (select oid from pg_database where datname = current_database()))`, pid).Scan(&building); err != nil {
		t.Fatal(err)
	}
	if !building {
		t.Fatalf("pg_stat_progress_create_index does not list session %d: its build was ended", pid)
	}
}

func giveWayLines(records *logtest.Recorder) []map[string]string {
	return warnings(records, "pgmigrate: cancelled a background index build that blocked the migration, which gives way to it")
}

func warnings(records *logtest.Recorder, start string) []map[string]string {
	var lines []map[string]string
	for _, record := range records.Records() {
		if record.Level != slog.LevelWarn || !strings.HasPrefix(record.Message, start) {
			continue
		}
		attrs := map[string]string{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value.String()
			return true
		})
		lines = append(lines, attrs)
	}
	return lines
}

func requireOneGiveWayLine(t *testing.T, records *logtest.Recorder, migration, index, table string, pid uint32) {
	t.Helper()
	want := map[string]string{"migration": migration, "index": index, "table": table, "pid": fmt.Sprint(pid), "mode": "ShareUpdateExclusiveLock"}
	lines := giveWayLines(records)
	if len(lines) != 1 || fmt.Sprint(lines[0]) != fmt.Sprint(want) {
		t.Fatalf("the cancel's WARN lines are %v, want one: %v", lines, want)
	}
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the cancel's WARN line goes to
func TestTheWatchCancelsABuildThatHoldsTheTableAMigrationWaitsFor(t *testing.T) {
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
	if err := (Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}}).Exec(ctx, tx, alterT(), nil); err != nil {
		t.Fatalf("Exec = %v, want nil: the lock watch cancels the build that holds t", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCancelled(t, ended)
	requireOneGiveWayLine(t, records, alterT().Name, "s_c", "t", pid)
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the cancel's WARN line goes to
func TestTheWatchCancelsABuildThatHoldsTheTableAMarkedDropWaitsFor(t *testing.T) {
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication, giveWayKey)
	runner := connect(t, ctx, url)
	drop := Migration{Version: 2, Name: "0002_drop.up.sql", SQL: "drop index concurrently if exists t_other", NonTransactional: true}
	locking := Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, IndexBuildTimeout: 2 * time.Second}
	if err := locking.ExecNonTransactional(ctx, runner, drop, nil); err != nil {
		t.Fatalf("ExecNonTransactional = %v, want nil: the lock watch cancels the build that holds t", err)
	}
	requireCancelled(t, ended)
	requireOneGiveWayLine(t, records, drop.Name, "s_c", "t", pid)
	if got := indexState(t, ctx, runner, "t_other"); got != (relation{}) {
		t.Fatalf("t_other = %+v, want it dropped", got)
	}
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the cancel's WARN line goes to
func TestTheWatchAndGiveWayOnCancelASessionThatHoldsAnyKeyOfTheList(t *testing.T) {
	const secondKey int64 = -9055102
	locking := Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey, secondKey}}
	t.Run("the watch", func(t *testing.T) {
		ctx := context.Background()
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)
		url := testpg.URL(t)
		pid, ended := buildHoldingT(t, ctx, url, giveWayApplication, secondKey)
		runner := connect(t, ctx, url)
		tx, err := runner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if err := locking.Exec(ctx, tx, alterT(), nil); err != nil {
			t.Fatalf("Exec = %v, want nil: the lock watch cancels S, which holds the list's second key", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		requireCancelled(t, ended)
		requireOneGiveWayLine(t, records, alterT().Name, "s_c", "t", pid)
	})
	t.Run("GiveWayOn", func(t *testing.T) {
		ctx := context.Background()
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)
		url := testpg.URL(t)
		pid, ended := buildHoldingT(t, ctx, url, giveWayApplication, secondKey)
		if err := locking.GiveWayOn(ctx, connect(t, ctx, url), alterT().Name, "t", ShareUpdateExclusiveLock); err != nil {
			t.Fatalf("GiveWayOn = %v, want nil", err)
		}
		requireOneGiveWayLine(t, records, alterT().Name, "s_c", "t", pid)
		requireCancelled(t, ended)
	})
}

func awaitTheRunnerBehind(t *testing.T, ctx context.Context, admin *pgx.Conn, runner, holder uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the runner, session %d, to wait for t behind session %d", runner, holder), func() (bool, bool) {
		var waits bool
		if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'relation'
				and relation = 't'::regclass and database = (select oid from pg_database where datname = current_database()))
			and $2::int = any(pg_blocking_pids($1))`, runner, holder).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
}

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
	locking, held := holdTheFirstGiveWayAnswer(t, url, Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, Clock: fake, Deadline: giveUp(t)})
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
	locking, held := holdTheFirstGiveWayAnswer(t, url, Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, RetryBudget: budget, Clock: fake, Deadline: giveUp(t)}.ForRun())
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
	locking, held := holdTheFirstGiveWayAnswer(t, url, Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, RetryBudget: budget, Clock: fake, Deadline: giveUp(t)}.ForRun())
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

//nolint:paralleltest // each row's logtest.SetDefault sets the process's default logger, which the cancel's WARN line goes to
func TestTheWatchCancelsAJobsDropThatHoldsTheTable(t *testing.T) {
	for _, row := range []struct {
		application string
		givesWay    bool
	}{
		{giveWayApplication, true},
		{"other", false},
	} {
		t.Run(row.application, func(t *testing.T) {
			ctx := context.Background()
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			url := testpg.URL(t)
			admin := connect(t, ctx, url)
			if _, err := admin.Exec(ctx, "create table t (c int); insert into t select generate_series(1, 10); create index t_x on t (c)"); err != nil {
				t.Fatal(err)
			}
			holderConn := connect(t, ctx, url)
			holder, err := holderConn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, "savepoint a; select c from t limit 1"); err != nil {
				t.Fatal(err)
			}
			s := applicationSession(t, ctx, url, row.application, giveWayKey)
			ended := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				_, err := s.Exec(ctx, "drop index concurrently t_x")
				return err
			})
			pid, holderPID := s.PgConn().PID(), holderConn.PgConn().PID()
			awaitHoldingTBehind(t, ctx, admin, pid, holderPID)
			if _, err := holder.Exec(ctx, "rollback to savepoint a"); err != nil {
				t.Fatal(err)
			}
			awaitHoldingTBehind(t, ctx, admin, pid, holderPID)
			runner := connect(t, ctx, url)
			tx, err := runner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			err = (Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}}).Exec(ctx, tx, alterT(), nil)
			if !row.givesWay {
				var timedOut *LockTimeoutError
				if !errors.As(err, &timedOut) {
					t.Fatalf("Exec = %v, want a *LockTimeoutError: the watch cancels no session of another application", err)
				}
				if lines := giveWayLines(records); len(lines) != 0 {
					t.Fatalf("the watch wrote cancels %v, want none", lines)
				}
				return
			}
			if err != nil {
				t.Fatalf("Exec = %v, want nil: the lock watch cancels the drop that holds t", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, "select 1"); err != nil {
				t.Fatalf("H's transaction = %v, want it still open", err)
			}
			requireCancelled(t, ended)
			requireOneGiveWayLine(t, records, alterT().Name, "t_x", "t", pid)
		})
	}
}

// Neither GiveWayOn nor the lock watch cancels a session other than one of GiveWayTo that holds
// a key of GiveWayKeys: S builds an index of t behind H's snapshot, holding SHARE UPDATE EXCLUSIVE on t, and
// after GiveWayOn over t the migration's alter of t times out at its lock, with S still building,
// where S is of another application though it holds the key, where S carries GiveWayTo's name and
// holds no key, and under a zero Locking, where S carries the job's name and holds its key, or
// carries the empty name and holds key 0, the zero Locking's own name and key. The control of the
// first row is a giveWayJobSession without its test of the name, of the second one without its
// test of the key, and of the last one a GiveWayOn and a lock watch without their test of an empty
// GiveWayTo: each cancels S, and Exec returns nil.
func TestNoSessionOutsideGiveWayToIsCancelled(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, application string
		keys              []int64
		locking           Locking
	}{
		{"a session of another application that holds the key under GiveWayTo", "other", []int64{giveWayKey}, Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, Timeout: time.Second}},
		{"a session of the job's name that holds no key under GiveWayTo", giveWayApplication, nil, Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, Timeout: time.Second}},
		{"a session of the job's name that holds the key under a zero Locking", giveWayApplication, []int64{giveWayKey}, Locking{}},
		{"a session with an empty application_name that holds key 0 under an empty GiveWayTo", "", []int64{0}, Locking{GiveWayKeys: []int64{0}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			url := testpg.URL(t)
			pid, ended := buildHoldingT(t, ctx, url, row.application, row.keys...)
			admin := connect(t, ctx, url)
			if err := row.locking.GiveWayOn(ctx, admin, alterT().Name, "t", ShareUpdateExclusiveLock); err != nil {
				t.Fatalf("GiveWayOn = %v, want nil", err)
			}
			runner := connect(t, ctx, url)
			tx, err := runner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			err = row.locking.Exec(ctx, tx, alterT(), nil)
			var timedOut *LockTimeoutError
			if !errors.As(err, &timedOut) {
				t.Fatalf("Exec after GiveWayOn = %v, want a *LockTimeoutError: neither GiveWayOn nor the lock watch cancels S, whose build holds t", err)
			}
			requireStillBuilding(t, ctx, admin, pid, ended)
		})
	}
}

func TestTheWatchCancelsNoBuildThatDoesNotBlockTheWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication, giveWayKey)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	alterU := Migration{Version: 2, Name: "0002_alter_u.up.sql", SQL: "alter table u add column d int"}
	err = (Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, Timeout: time.Second}).Exec(ctx, tx, alterU, nil)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("Exec = %v, want a *LockTimeoutError: u's ACCESS EXCLUSIVE waits for H, not for S", err)
	}
	if wait := timedOut.Wait; wait == nil || wait.LockType != "relation" || wait.Object != "u" || wait.Mode != "AccessExclusiveLock" {
		t.Fatalf("the error's wait is %+v, want the relation lock AccessExclusiveLock on u, which the watch read", wait)
	}
	requireStillBuilding(t, ctx, connect(t, ctx, url), pid, ended)
}

func TestTheWatchCancelsNoJobSessionThatHoldsNoLockOnTheWaitedTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication, giveWayKey)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	locked := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := tx.Exec(ctx, "lock table t in share update exclusive mode")
		return err
	})
	admin := connect(t, ctx, url)
	runnerPID := runner.PgConn().PID()
	awaitTheRunnerBehind(t, ctx, admin, runnerPID, pid)
	cancelOver := func(table string) []gaveWay {
		t.Helper()
		var row bool
		var signalled []gaveWay
		if err := admin.QueryRow(ctx, `select true`+giveWayColumn("$1", "$2", "$4")+`
			from (select 'relation'::text as locktype, to_regclass($3::text)::oid as relation, d.oid as database, $1::int as pid
				from pg_database d where d.datname = current_database()) w`, runnerPID, giveWayApplication, table, []int64{giveWayKey}).Scan(&row, &signalled); err != nil {
			t.Fatal(err)
		}
		return signalled
	}
	if signalled := cancelOver("u"); len(signalled) != 0 {
		t.Fatalf("over a reading of a wait for u that has ended, the cancel signalled %v, want none: S holds no lock on u, though it blocks the runner's wait for t", signalled)
	}
	requireStillBuilding(t, ctx, admin, pid, ended)
	if signalled := cancelOver("t"); len(signalled) != 1 || signalled[0].PID != pid {
		t.Fatalf("over a reading of the wait for t, the cancel signalled %v, want S, %d, which holds t", signalled, pid)
	}
	requireCancelled(t, ended)
	if err := testwait.Receive(t, "the runner's lock of t once S is cancelled", locked); err != nil {
		t.Fatalf("the runner's lock of t = %v, want nil", err)
	}
}

func TestTheWatchCancelsNoBuildThatAWaitForOlderSnapshotsMeets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, `create table t (c int); insert into t select generate_series(1, 600);
		create table u (c int);
		create function slow_true(c int) returns boolean language plpgsql immutable as $$
		begin
			perform pg_sleep(0.05);
			return true;
		end $$`); err != nil {
		t.Fatal(err)
	}
	s := applicationSession(t, ctx, url, giveWayApplication, giveWayKey)
	sPID := s.PgConn().PID()
	scanned := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := s.Exec(ctx, "create index concurrently s_p on t (c) where slow_true(c)")
		return err
	})
	testwait.Until(t, "S's partial build to scan t", func() (bool, bool) {
		var scanning bool
		if err := admin.QueryRow(ctx, `select exists(select 1 from pg_stat_progress_create_index where pid = $1
			and datid = (select oid from pg_database where datname = current_database())
			and phase = 'building index: scanning table')`, sPID).Scan(&scanning); err != nil {
			t.Fatal(err)
		}
		return scanning, scanning
	})
	runner := connect(t, ctx, url)
	runnerPID := runner.PgConn().PID()
	build := Migration{Version: 2, Name: "0002_u.up.sql", SQL: "create index concurrently if not exists u_c on u (c)", NonTransactional: true}
	built := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, IndexBuildTimeout: 2 * time.Second}.ExecNonTransactional(ctx, runner, build, nil)
	})
	testwait.Until(t, "u's build to wait on S's virtualxid", func() (bool, bool) {
		var waits bool
		if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'virtualxid')
			and $2::int = any(pg_blocking_pids($1))`, runnerPID, sPID).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	err := testwait.Receive(t, "u's build to give up", built)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("ExecNonTransactional = %v, want a *LockTimeoutError: nothing cancels S at a virtualxid wait", err)
	}
	requireStillBuilding(t, ctx, admin, sPID, scanned)
}

func deadlockCheckAfter(t *testing.T, ctx context.Context, conn *pgx.Conn, bound time.Duration) {
	t.Helper()
	var maySet bool
	if err := conn.QueryRow(ctx, "select has_parameter_privilege('deadlock_timeout', 'SET')").Scan(&maySet); err != nil {
		t.Fatal(err)
	}
	if !maySet {
		t.Logf("this login may not set deadlock_timeout: session %d keeps the server's, and the runner's check comes first only by the lead of its wait over the other session's", conn.PgConn().PID())
		return
	}
	if _, err := conn.Exec(ctx, "select set_config('deadlock_timeout', $1, false)", fmt.Sprintf("%dms", bound.Milliseconds())); err != nil {
		t.Fatal(err)
	}
}

func requireRetriedAfterDeadlock(t *testing.T, err error, attempts []error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if len(attempts) == 0 || !errors.As(attempts[0], &pgErr) || pgErr.Code != pgerrcode.DeadlockDetected {
		t.Fatalf("the run's attempts = %v, want the first to fail with SQLSTATE %s: the runner's own deadlock check did not end it", attempts, pgerrcode.DeadlockDetected)
	}
	t.Logf("Postgres's detail of the first attempt's 40P01: %q", pgErr.Detail)
	if err != nil || len(attempts) != 2 {
		t.Fatalf("RetryLockTimeouts = %v after %d attempts, want nil after two: it tries an attempt that lost a deadlock again", err, len(attempts))
	}
}

//nolint:paralleltest // which backend Postgres picks as the deadlock's victim depends on whose deadlock_timeout check runs first, and other tests' load on the server would change that order
func TestARunRetriesADeadlockWithASessionThatGivesWay(t *testing.T) {
	for _, application := range []string{giveWayApplication, "other"} {
		t.Run(application, func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			ctx := context.Background()
			url := testpg.URL(t)
			admin := connect(t, ctx, url)
			if _, err := admin.Exec(ctx, "create table t (c int); insert into t select generate_series(1, 10); create index t_other on t (c)"); err != nil {
				t.Fatal(err)
			}
			s := applicationSession(t, ctx, url, application, giveWayKey)
			deadlockCheckAfter(t, ctx, s, 20*time.Second)
			writerConn := connect(t, ctx, url)
			writer, err := writerConn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
			if _, err := writer.Exec(ctx, "insert into t values (11)"); err != nil {
				t.Fatal(err)
			}
			built := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				_, err := s.Exec(ctx, "create index concurrently t_s on t (c)")
				return err
			})
			sPID, writerPID := s.PgConn().PID(), writerConn.PgConn().PID()
			testwait.Until(t, "S to wait for W", func() (bool, bool) {
				var waits bool
				if err := admin.QueryRow(ctx, "select $2::int = any(pg_blocking_pids($1))", sPID, writerPID).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})
			runner := connect(t, ctx, url)
			deadlockCheckAfter(t, ctx, runner, 3*time.Second)
			runnerPID := runner.PgConn().PID()
			drop := Migration{Version: 2, Name: "0002_drop.up.sql", SQL: "drop index concurrently if exists t_other", NonTransactional: true}
			locking := Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, Deadline: giveUp(t)}.ForRun()
			fake := clocktest.New(time.Unix(0, 0).UTC())
			retry := locking
			retry.Clock = clocktest.WithNow(fake, time.Now)
			var attempts []error
			done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				return retry.RetryLockTimeouts(ctx, drop.Name, func(ctx context.Context) error {
					err := locking.ExecNonTransactional(ctx, runner, drop, nil)
					attempts = append(attempts, err)
					return err
				})
			})
			testwait.Until(t, "the drop to wait for SHARE UPDATE EXCLUSIVE on t", func() (bool, bool) {
				var waits bool
				if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'relation'
					and relation = 't'::regclass and database = (select oid from pg_database where datname = current_database()))`, runnerPID).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			builtErr := testwait.Receive(t, "S's build to return", built)
			var pgErr *pgconn.PgError
			if errors.As(builtErr, &pgErr) && pgErr.Code == pgerrcode.DeadlockDetected {
				t.Fatalf("the deadlock ended S's build rather than the drop (detail %q): the drop's own deadlock check must come first", pgErr.Detail)
			}
			if builtErr != nil {
				t.Fatalf("S's build = %v, want it to finish once the drop has aborted", builtErr)
			}
			awaitRetryPause(t, fake, done, "the pause after the lost deadlock", fake.Now().Add(LockTimeoutRetryPause))
			fake.Advance(LockTimeoutRetryPause)
			err = testwait.Receive(t, "the run's drop to return", done)
			requireRetriedAfterDeadlock(t, err, attempts)
			lost := warnings(records, "pgmigrate: a migration lost a deadlock")
			if len(lost) != 1 || lost[0]["attempt"] != "1" || lost[0]["reason"] == "" {
				t.Fatalf("the run's lines about its lost deadlock are %v, want one, of attempt 1 with its reason", lost)
			}
			if bound, named := lost[0]["lock_timeout"]; named {
				t.Errorf("the line about the lost deadlock names lock_timeout %s, but no timeout ended the attempt", bound)
			}
			if got := indexState(t, ctx, admin, "t_s"); !got.Valid {
				t.Fatalf("t_s after the retried drop of t_other = %+v, want it still valid", got)
			}
			if got := indexState(t, ctx, admin, "t_other"); got != (relation{}) {
				t.Fatalf("t_other = %+v, want it dropped", got)
			}
		})
	}
}

//nolint:paralleltest // which backend Postgres picks as the deadlock's victim depends on whose deadlock_timeout check runs first, and other tests' load on the server would change that order
func TestATransactionalAttemptThatDeadlocksWithTheJobIsTriedAgain(t *testing.T) {
	type shape struct {
		name, sql, jHolds, waitedOn, jThen string
	}
	for _, at := range []shape{
		{"first lock", "alter table a add column x int; alter table t add column y int",
			"lock table t in share update exclusive mode", "t", "lock table a in share update exclusive mode"},
		{"statement", "alter table t add column y int; insert into a values (1)",
			"lock table a in share mode", "a", "lock table t in share update exclusive mode"},
	} {
		for _, application := range []string{giveWayApplication, "other"} {
			t.Run(at.name+"/"+application, func(t *testing.T) {
				ctx := context.Background()
				url := testpg.URL(t)
				admin := connect(t, ctx, url)
				if _, err := admin.Exec(ctx, "create table a (c int); create table t (c int)"); err != nil {
					t.Fatal(err)
				}
				j := applicationSession(t, ctx, url, application, giveWayKey)
				deadlockCheckAfter(t, ctx, j, 20*time.Second)
				jTx, err := j.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = jTx.Rollback(context.Background()) })
				if _, err := jTx.Exec(ctx, at.jHolds); err != nil {
					t.Fatal(err)
				}
				runner := connect(t, ctx, url)
				deadlockCheckAfter(t, ctx, runner, FirstLockTimeout*3/4)
				runnerPID := runner.PgConn().PID()
				migration := Migration{Version: 2, Name: "0002_two.up.sql", SQL: at.sql}
				locking := Locking{GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, Deadline: giveUp(t)}.ForRun()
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
				requireRetriedAfterDeadlock(t, err, attempts)
			})
		}
	}
}
