package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

// giveWayApplication is the application_name the tests' Locking gives way to: a session S of it
// stands for a background job's build or drop.
const giveWayApplication = "test-give-way"

// alterT is a transactional migration whose first lock, SHARE UPDATE EXCLUSIVE on t, waits for a
// concurrent build or drop that holds t.
func alterT() Migration {
	return Migration{Version: 2, Name: "0002_alter.up.sql", SQL: "alter table t add column d int"}
}

// applicationSession opens a connection to url whose session's application_name is application.
func applicationSession(t *testing.T, ctx context.Context, url, application string) *pgx.Conn {
	t.Helper()
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "select set_config('application_name', $1, false)", application); err != nil {
		t.Fatal(err)
	}
	return conn
}

// awaitHoldingTBehind waits until session pid holds SHARE UPDATE EXCLUSIVE on t and waits on a
// virtualxid that pg_blocking_pids names holder for: a concurrent build or drop of t that waits for
// an older transaction while it holds its table.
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

// buildHoldingT makes table t, of ten rows, and table u, of one, which session H reads in an open
// repeatable-read transaction, and starts session S, of application application, on a concurrent
// build of s_c on t. It returns once S waits for H's older snapshot while it holds SHARE UPDATE
// EXCLUSIVE on t, with S's pid and where S's statement's error comes.
func buildHoldingT(t *testing.T, ctx context.Context, url, application string) (pid uint32, ended <-chan error) {
	t.Helper()
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, `create table t (c int); insert into t select generate_series(1, 10);
		create table u (c int); insert into u values (1)`); err != nil {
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
	s := applicationSession(t, ctx, url, application)
	ended = goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := s.Exec(ctx, "create index concurrently s_c on t (c)")
		return err
	})
	pid = s.PgConn().PID()
	awaitHoldingTBehind(t, ctx, admin, pid, holderConn.PgConn().PID())
	return pid, ended
}

// requireCancelled waits for S's statement and fails t unless a cancel ended it, SQLSTATE 57014.
func requireCancelled(t *testing.T, ended <-chan error) {
	t.Helper()
	err := testwait.Receive(t, "S's statement to end", ended)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("S's statement = %v, want SQLSTATE 57014: the lock watch cancels it", err)
	}
}

// requireStillBuilding fails t unless session pid still builds: its statement has not returned and
// pg_stat_progress_create_index lists it.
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

// giveWayLines are the attributes of each WARN record of a cancel the lock watch sent under
// GiveWayTo, in the order written.
func giveWayLines(records *logtest.Recorder) []map[string]string {
	var lines []map[string]string
	for _, record := range records.Records() {
		if record.Level != slog.LevelWarn || record.Message != "pgmigrate: cancelled a background index build that blocked the migration, which gives way to it" {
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

// requireOneGiveWayLine fails t unless the lock watch wrote exactly one WARN line of a cancel, for
// alterT's first lock, SHARE UPDATE EXCLUSIVE on table, which session pid blocked while it built
// or dropped index.
func requireOneGiveWayLine(t *testing.T, records *logtest.Recorder, index, table string, pid uint32) {
	t.Helper()
	want := map[string]string{"migration": "0002_alter.up.sql", "index": index, "table": table, "pid": fmt.Sprint(pid), "mode": "ShareUpdateExclusiveLock"}
	lines := giveWayLines(records)
	if len(lines) != 1 || fmt.Sprint(lines[0]) != fmt.Sprint(want) {
		t.Fatalf("the cancel's WARN lines are %v, want one: %v", lines, want)
	}
}

// Under GiveWayTo the lock watch cancels a session of that application that blocks a relation lock
// the runner waits for. Session S, a concurrent build of s_c on t, waits for H's older snapshot
// while it holds SHARE UPDATE EXCLUSIVE on t, and Exec's first lock on t waits for S. The watch's
// reading of that wait cancels S, whose statement fails with 57014, and the migration applies
// within its 5 s Timeout: its first lock, of 2 s, does not time out. The watch writes one WARN line
// for S, naming s_c, t and S's pid.
func TestTheWatchCancelsABuildThatHoldsTheTableAMigrationWaitsFor(t *testing.T) {
	// Not parallel: it swaps the default logger to read the watch's WARN line.
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := (Locking{GiveWayTo: giveWayApplication}).Exec(ctx, tx, alterT(), nil); err != nil {
		t.Fatalf("Exec = %v, want nil: the lock watch cancels the build that holds t", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCancelled(t, ended)
	requireOneGiveWayLine(t, records, "s_c", "t", pid)
}

// holdRowAfterCancels is query with its row held half a second on the server once the query has
// made it, its cancels with it: Postgres evaluates the outer qual, and its pg_sleep, only on a row
// that the limited subquery has already made.
func holdRowAfterCancels(query string) string {
	return "select * from (" + query + ") q where q.locktype::text || pg_sleep(0.5)::text is not null"
}

// The reading that cancels S lets Exec's first lock through, and watchExec stops the watch once
// that lock is granted, which can be before the reading's row has come back: the watch must still
// read the row and write S's WARN line. Here each reading's row waits half a second on the server
// after its cancels (holdRowAfterCancels), so the stop comes first.
func TestTheWatchLogsACancelWhoseRowComesAfterItsStop(t *testing.T) {
	// Not parallel: it swaps the default logger to read the watch's WARN line.
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	held := Locking{GiveWayTo: giveWayApplication, watchOptions: []watchOption{withRewrittenReadings(holdRowAfterCancels)}}
	if err := held.Exec(ctx, tx, alterT(), nil); err != nil {
		t.Fatalf("Exec = %v, want nil: the lock watch cancels the build that holds t", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCancelled(t, ended)
	requireOneGiveWayLine(t, records, "s_c", "t", pid)
}

// Nor may the attempt's cut end the reading that cancels S before its row comes back. On a fake
// clock the run's budget puts the cut 1 s past the start, and the first lock's first reading, an
// interval in, cancels S and holds its row half a second on the server (holdRowAfterCancels). Once
// S's statement has ended, the test moves the fake to the cut, while that row is still held: the
// watch must still read the row and write S's WARN line, and Exec applies the migration.
func TestTheWatchLogsACancelWhoseRowComesAfterTheCut(t *testing.T) {
	// Not parallel: it swaps the default logger to read the watch's WARN line.
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	const budget = time.Second
	held := Locking{GiveWayTo: giveWayApplication, RetryBudget: budget, Clock: fake, watchOptions: []watchOption{withRewrittenReadings(holdRowAfterCancels)}}.ForRun()
	applied := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return held.Exec(ctx, tx, alterT(), nil)
	})
	interval := watchInterval(held.firstLockTimeout())
	fake.AwaitArmedAt(t, "the first lock's first watch tick", start.Add(interval))
	// The watch arms its cut after its first tick, as a wait from the fake's present, so a move
	// before then would arm the cut late.
	fake.AwaitArmedAt(t, "the attempt's cut", start.Add(budget))
	fake.Advance(interval)
	requireCancelled(t, ended)
	fake.Advance(budget - interval)
	if err := testwait.Receive(t, "Exec to return", applied); err != nil {
		t.Fatalf("Exec = %v, want nil: the lock watch cancels the build that holds t", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireOneGiveWayLine(t, records, "s_c", "t", pid)
}

// A concurrent drop holds its table too: S's drop index concurrently t_x holds SHARE UPDATE
// EXCLUSIVE on t and waits on the virtualxid of H, whose transaction read t inside savepoint a.
// Once S waits, H rolls back to the savepoint, so it holds no lock on t and stays open, and S
// still waits on it. Exec's first lock on t waits for S alone; under GiveWayTo the watch cancels S,
// whose statement fails with 57014, the migration applies within its 5 s Timeout while H stays
// open, and the watch writes one WARN line naming t_x, t and S's pid. The same with S's
// application_name other times out, with a *LockTimeoutError, and writes no such line.
func TestTheWatchCancelsAJobsDropThatHoldsTheTable(t *testing.T) {
	// Not parallel: it swaps the default logger to read the watch's WARN line.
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
			s := applicationSession(t, ctx, url, row.application)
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
			err = (Locking{GiveWayTo: giveWayApplication}).Exec(ctx, tx, alterT(), nil)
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
			requireOneGiveWayLine(t, records, "t_x", "t", pid)
		})
	}
}

// The watch cancels only a session of GiveWayTo's application: with S's application_name other,
// Exec under a Timeout of 1 s gives up on its first lock with a *LockTimeoutError, and
// pg_stat_progress_create_index still lists S's build.
func TestTheWatchCancelsNoSessionOfAnotherApplication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, "other")
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	err = (Locking{GiveWayTo: giveWayApplication, Timeout: time.Second}).Exec(ctx, tx, alterT(), nil)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("Exec = %v, want a *LockTimeoutError", err)
	}
	requireStillBuilding(t, ctx, connect(t, ctx, url), pid, ended)
}

// The watch cancels only a session that blocks the wait it reads. S, of GiveWayTo's application,
// builds on t, and the migration alters u, whose ACCESS EXCLUSIVE waits for H's read of u alone: a
// relation wait that S does not block. Exec under a Timeout of 1 s gives up with a
// *LockTimeoutError naming that wait, and S still builds.
func TestTheWatchCancelsNoBuildThatDoesNotBlockTheWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	alterU := Migration{Version: 2, Name: "0002_alter_u.up.sql", SQL: "alter table u add column d int"}
	err = (Locking{GiveWayTo: giveWayApplication, Timeout: time.Second}).Exec(ctx, tx, alterU, nil)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("Exec = %v, want a *LockTimeoutError: u's ACCESS EXCLUSIVE waits for H, not for S", err)
	}
	if wait := timedOut.Wait; wait == nil || wait.LockType != "relation" || wait.Object != "u" || wait.Mode != "AccessExclusiveLock" {
		t.Fatalf("the error's wait is %+v, want the relation lock AccessExclusiveLock on u, which the watch read", wait)
	}
	requireStillBuilding(t, ctx, connect(t, ctx, url), pid, ended)
}

// The watch cancels no session at a wait of any locktype but relation. S, of GiveWayTo's
// application, builds a partial index on t, whose predicate sleeps on each row, so S keeps a
// snapshot through its long table scan. A marked build on u, under GiveWayTo and an
// IndexBuildTimeout of 2 s, waits for older snapshots on S's virtualxid, which the test reads
// before the build returns: the build times out with a *LockTimeoutError, and S still builds, in
// the same backend.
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
	s := applicationSession(t, ctx, url, giveWayApplication)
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
		return Locking{GiveWayTo: giveWayApplication, IndexBuildTimeout: 2 * time.Second}.ExecNonTransactional(ctx, runner, build, nil)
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

// A Locking with no GiveWayTo, cipherd's runner's, cancels no session: with S, of the application
// a Locking could give way to, holding t, the zero Locking's Exec gives up on its first lock with a
// *LockTimeoutError, and pg_stat_progress_create_index still lists S's build.
func TestAZeroLockingCancelsNoSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	pid, ended := buildHoldingT(t, ctx, url, giveWayApplication)
	runner := connect(t, ctx, url)
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	err = Locking{}.Exec(ctx, tx, alterT(), nil)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("Exec = %v, want a *LockTimeoutError", err)
	}
	requireStillBuilding(t, ctx, connect(t, ctx, url), pid, ended)
}

// A marked build's or drop's 40P01 whose detail names a process that pg_stat_activity no longer
// lists, such as a background build that has ended, is a *GiveWayDeadlockError under GiveWayTo,
// naming that process, and the error itself without GiveWayTo. The control is the same deadlock
// with a live session of another application: the error itself under GiveWayTo too. The detail
// is written as Postgres writes it (TestARunRetriesADeadlockWithASessionThatGivesWay logs one).
func TestADeadlockWithAProcessThatNoLongerExistsIsRetried(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	ended := connect(t, ctx, url)
	endedPID := ended.PgConn().PID()
	if err := ended.Close(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, fmt.Sprintf("session %d to leave pg_stat_activity", endedPID), func() (bool, bool) {
		var listed bool
		if err := runner.QueryRow(ctx, "select exists(select 1 from pg_stat_activity where pid = $1)", endedPID).Scan(&listed); err != nil {
			t.Fatal(err)
		}
		return !listed, !listed
	})
	otherPID := applicationSession(t, ctx, url, "other").PgConn().PID()
	deadlock := func(pid uint32) (*pgconn.PgError, error) {
		pgErr := &pgconn.PgError{Severity: "ERROR", Code: "40P01", Message: "deadlock detected", Detail: fmt.Sprintf(
			"Process %d waits for ShareUpdateExclusiveLock on relation 16384 of database 16385; blocked by process %d.\n"+
				"Process %d waits for ShareLock on virtual transaction 4/12; blocked by process %d.",
			runner.PgConn().PID(), pid, pid, runner.PgConn().PID())}
		return pgErr, fmt.Errorf("migration 0002_drop.up.sql: %w", pgErr)
	}

	pgErr, err := deadlock(endedPID)
	got := Locking{GiveWayTo: giveWayApplication}.giveWayDeadlock(ctx, runner, "0002_drop.up.sql", err)
	var gaveWay *GiveWayDeadlockError
	if !errors.As(got, &gaveWay) {
		t.Fatalf("under GiveWayTo the deadlock is %v, want a *GiveWayDeadlockError", got)
	}
	if gaveWay.Migration != "0002_drop.up.sql" || !slices.Equal(gaveWay.PIDs, []uint32{endedPID}) || gaveWay.Err != pgErr {
		t.Fatalf("*GiveWayDeadlockError = %+v, want migration 0002_drop.up.sql, PIDs [%d] and Postgres's error", gaveWay, endedPID)
	}
	if got := (Locking{}).giveWayDeadlock(ctx, runner, "0002_drop.up.sql", err); got != err {
		t.Fatalf("without GiveWayTo the deadlock is %v, want the error itself", got)
	}

	_, err = deadlock(otherPID)
	if got := (Locking{GiveWayTo: giveWayApplication}).giveWayDeadlock(ctx, runner, "0002_drop.up.sql", err); got != err {
		t.Fatalf("a deadlock with a live session of another application is %v, want the error itself", got)
	}
}

// Under GiveWayTo a run tries a marked drop again after a deadlock with a session that gives way.
// W holds an uncommitted insert into t, and S starts a concurrent build of t_s on t, which waits
// for W. The run's drop of t_other, at the default IndexBuildTimeout, whose watch first reads 12 s
// in, takes its snapshot and waits for S's SHARE UPDATE EXCLUSIVE on t. The test commits W the
// moment the drop waits, so S reaches its wait for older snapshots, which waits for the drop, well
// inside the drop's first second, and the drop's own deadlock check, at the default
// deadlock_timeout of 1 s, ends the drop with 40P01. RetryLockTimeouts returns nil: S's index is
// valid once the drop has aborted, and the second attempt drops t_other with nothing to cancel.
// The same run with S's application_name other returns the 40P01. Where S rather than the drop is
// ended, the test fails saying so; it logs the 40P01's detail as Postgres wrote it.
func TestARunRetriesADeadlockWithASessionThatGivesWay(t *testing.T) {
	// Not parallel: its deadlock check is timed. S raises its own deadlock_timeout to 10 s where its
	// role may (has_parameter_privilege), so that the drop's check is the one that ends the
	// deadlock; a role that may not, such as a pod's, leaves the drop only the lead of its wait over
	// S's, which the package's parallel tests would eat into.
	for _, row := range []struct {
		application string
		retried     bool
	}{
		{giveWayApplication, true},
		{"other", false},
	} {
		t.Run(row.application, func(t *testing.T) {
			ctx := context.Background()
			url := testpg.URL(t)
			admin := connect(t, ctx, url)
			if _, err := admin.Exec(ctx, "create table t (c int); insert into t select generate_series(1, 10); create index t_other on t (c)"); err != nil {
				t.Fatal(err)
			}
			s := applicationSession(t, ctx, url, row.application)
			var maySetDeadlockTimeout bool
			if err := s.QueryRow(ctx, "select has_parameter_privilege('deadlock_timeout', 'SET')").Scan(&maySetDeadlockTimeout); err != nil {
				t.Fatal(err)
			}
			if maySetDeadlockTimeout {
				if _, err := s.Exec(ctx, "select set_config('deadlock_timeout', '10s', false)"); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Log("this login may not set deadlock_timeout: S keeps the server's, and the drop's check comes first only by the lead of its wait over S's")
			}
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
			runnerPID := runner.PgConn().PID()
			drop := Migration{Version: 2, Name: "0002_drop.up.sql", SQL: "drop index concurrently if exists t_other", NonTransactional: true}
			locking := Locking{GiveWayTo: giveWayApplication}.ForRun()
			// attempts is written on the retry's goroutine and read once done has delivered.
			var attempts []error
			done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				return locking.RetryLockTimeouts(ctx, drop.Name, func(ctx context.Context) error {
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
			err = testwait.Receive(t, "the run's drop to return", done)
			builtErr := testwait.Receive(t, "S's build to return", built)
			var pgErr *pgconn.PgError
			if errors.As(builtErr, &pgErr) && pgErr.Code == "40P01" {
				t.Fatalf("the deadlock ended S's build rather than the drop (detail %q): the drop's own deadlock check must come first", pgErr.Detail)
			}
			if builtErr != nil {
				t.Fatalf("S's build = %v, want it to finish once the drop has aborted", builtErr)
			}
			if got := indexState(t, ctx, admin, "t_s"); !got.Valid {
				t.Fatalf("t_s = %+v, want it valid", got)
			}
			if len(attempts) == 0 || !errors.As(attempts[0], &pgErr) || pgErr.Code != "40P01" {
				t.Fatalf("the run's attempts = %v, want the first to fail with SQLSTATE 40P01: the drop's own deadlock check did not end it", attempts)
			}
			t.Logf("Postgres's detail of the drop's 40P01: %q", pgErr.Detail)
			var gaveWay *GiveWayDeadlockError
			if !row.retried {
				if !errors.As(err, &pgErr) || pgErr.Code != "40P01" || errors.As(err, &gaveWay) || len(attempts) != 1 {
					t.Fatalf("RetryLockTimeouts = %v after %d attempts, want the drop's 40P01 after one", err, len(attempts))
				}
				return
			}
			if err != nil {
				t.Fatalf("RetryLockTimeouts = %v, want nil: it tries the drop again after the deadlock", err)
			}
			if !errors.As(attempts[0], &gaveWay) || !slices.Contains(gaveWay.PIDs, sPID) || len(attempts) != 2 {
				t.Fatalf("the run's attempts = %v, want two, the first a *GiveWayDeadlockError naming S, %d", attempts, sPID)
			}
			if got := indexState(t, ctx, admin, "t_other"); got != (relation{}) {
				t.Fatalf("t_other = %+v, want it dropped", got)
			}
		})
	}
}
