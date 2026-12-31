package pgmigrate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALockingsRetriesPauseOnItsClock(t *testing.T) {
	t.Parallel()
	lockTimeout := &LockTimeoutError{Migration: "0001_held.up.sql", Timeout: LockTimeout, Err: &pgconn.PgError{Code: pgerrcode.LockNotAvailable}}
	isLockTimeout := func(err error) bool {
		var timedOut *LockTimeoutError
		return errors.As(err, &timedOut) && timedOut == lockTimeout
	}
	isError := func(want *pgconn.PgError) func(error) bool {
		return func(err error) bool {
			var pgErr *pgconn.PgError
			return errors.As(err, &pgErr) && pgErr == want
		}
	}
	pgTimeout := &pgconn.PgError{Code: pgerrcode.LockNotAvailable}
	deadlock := &pgconn.PgError{Code: pgerrcode.DeadlockDetected}
	production := append([]time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, slices.Repeat([]time.Duration{10 * time.Second}, 16)...)
	for _, row := range []struct {
		name     string
		retry    func(Locking, context.Context, string, func(context.Context) error) error
		timedOut error
		found    func(error) bool
	}{
		{"RetryLockTimeouts of a *LockTimeoutError", Locking.RetryLockTimeouts, lockTimeout, isLockTimeout},
		{"RetryVersionTableLockTimeouts of a *LockTimeoutError", Locking.RetryVersionTableLockTimeouts, lockTimeout, isLockTimeout},
		{"RetryVersionTableLockTimeouts of SQLSTATE 55P03", Locking.RetryVersionTableLockTimeouts, pgTimeout, isError(pgTimeout)},
		{"RetryTableLockTimeouts of SQLSTATE 55P03", retryTable, pgTimeout, isError(pgTimeout)},
		{"RetryLockTimeouts of SQLSTATE 40P01", Locking.RetryLockTimeouts, deadlock, isError(deadlock)},
		{"RetryTableLockTimeouts of SQLSTATE 40P01", retryTable, deadlock, isError(deadlock)},
	} {
		for _, budget := range []struct {
			name   string
			budget time.Duration
			span   time.Duration
			pauses []time.Duration
		}{
			{"production's budget", 0, 0, production},
			{"a budget the fifth attempt's start reaches exactly", 24 * time.Second, 0, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second}},
			{"threeAttempts", threeAttempts, 0, []time.Duration{2 * time.Second, 4 * time.Second}},
			{"a budget shorter than the first pause", time.Second, 0, nil},
			{"attempts that each wait a concurrent build's bound", 0, IndexBuildLockTimeout, nil},
		} {
			t.Run(row.name+", "+budget.name, func(t *testing.T) {
				t.Parallel()
				start := time.Unix(0, 0).UTC()
				fake := clocktest.New(start)
				var attempts atomic.Int32
				done := make(chan error, 1)
				go func() {
					done <- row.retry(Locking{RetryBudget: budget.budget, Clock: fake}, context.Background(), "held", func(context.Context) error {
						attempts.Add(1)
						if budget.span > 0 {
							fake.Advance(budget.span)
						}
						return row.timedOut
					})
				}()
				at := start
				for i, pause := range budget.pauses {
					n := int32(i + 1)
					at = at.Add(budget.span)
					due := at.Add(pause)
					awaitRetryPause(t, fake, done, fmt.Sprintf("the pause of %v after attempt %d", pause, n), due)
					if got := attempts.Load(); got != n {
						t.Fatalf("%d attempts ran before pause %d, want %d", got, n, n)
					}
					fake.Advance(due.Sub(fake.Now()))
					at = due
				}
				err := testwait.Receive(t, "the retry to give up after its last attempt", done)
				want := len(budget.pauses) + 1
				if got := attempts.Load(); got != int32(want) {
					t.Errorf("%d attempts ran, want %d", got, want)
				}
				if prefix := "after " + attemptsMade(want) + ": "; err == nil || !strings.HasPrefix(err.Error(), prefix) {
					t.Errorf("the retry returned %v, want an error starting %q", err, prefix)
				}
				if !row.found(err) {
					t.Errorf("the retry returned %v, in which errors.As does not find the attempts' timeout %v", err, row.timedOut)
				}
			})
		}
	}
}

type sleepsAtOnce struct{ *clocktest.Fake }

func (c sleepsAtOnce) Sleep(_ context.Context, d time.Duration) error {
	c.Advance(d)
	return nil
}

//nolint:paralleltest // each row's logtest.SetDefault sets the process's default logger, which the retry's WARN lines go to
func TestARetrysLinesNameLockTimeoutOnlyWhereALockWaitEndedTheAttempt(t *testing.T) {
	for _, row := range []struct {
		lost  string
		ended *pgconn.PgError
		bound bool
	}{
		{"gave up waiting for a lock", &pgconn.PgError{Code: pgerrcode.LockNotAvailable, Message: "canceling statement due to lock timeout"}, true},
		{"was refused a lock", &pgconn.PgError{Code: pgerrcode.LockNotAvailable, Message: `could not obtain lock on relation "held"`}, false},
		{"lost a deadlock", &pgconn.PgError{Code: pgerrcode.DeadlockDetected}, false},
		{"could not serialize", &pgconn.PgError{Code: pgerrcode.SerializationFailure}, false},
	} {
		t.Run(row.lost, func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			err := Locking{RetryBudget: 3 * time.Second, Clock: sleepsAtOnce{clocktest.New(time.Unix(0, 0).UTC())}}.RetryTableConflicts(t.Context(), "a fill", "held", func(context.Context) error { return row.ended })
			if !errors.Is(err, row.ended) {
				t.Fatalf("the retry returned %v, want the attempts' error %v", err, row.ended)
			}
			paused, last := warnings(records, "pgmigrate: a fill "+row.lost+"; after its pause"), warnings(records, "pgmigrate: a fill "+row.lost+" on its last attempt")
			if len(paused) == 0 || len(last) != 1 {
				t.Fatalf("the retry wrote %d lines about a pause and %d about its last attempt, want at least one and one", len(paused), len(last))
			}
			for _, line := range append(paused, last...) {
				if bound, named := line["lock_timeout"]; named != row.bound {
					t.Errorf("the line of attempt %s names lock_timeout %q: %t, want %t", line["attempt"], bound, named, row.bound)
				}
			}
		})
	}
}

func TestARunsRetryBudgetCoversEveryStepOfTheRun(t *testing.T) {
	t.Parallel()
	spent := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second}
	for _, row := range []struct {
		name          string
		forRun        bool
		step1Pauses   []time.Duration
		step1LateWake time.Duration
		step1Last     time.Duration
		step1GivesUp  bool
		step2Attempts int
		step2Pauses   []time.Duration
	}{
		{"a step begun with the budget not yet spent", true, spent[:3], 0, 0, false, 3, []time.Duration{2 * time.Second, 4 * time.Second}},
		{"a step begun with the budget spent exactly", true, spent, 0, 0, false, 1, nil},
		{"a step whose last pause wakes past the end of the budget", true, spent, time.Second, 0, true, 0, nil},
		{"a step after a long successful step", true, nil, 0, 10 * time.Minute, false, 5, spent},
		{"control of the budget spent exactly: a budget for each step", false, spent, 0, 0, false, 5, spent},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Unix(0, 0).UTC()
			fake := clocktest.New(start)
			var late atomic.Int64
			retry := clocktest.WithNow(fake, func() time.Time { return fake.Now().Add(time.Duration(late.Load())) })
			run := Locking{RetryBudget: 24 * time.Second, Clock: retry}
			if row.forRun {
				run.Deadline = giveUp(t)
				run = run.ForRun()
			}
			pgTimeout := &pgconn.PgError{Code: pgerrcode.LockNotAvailable}
			lockTimeout := &LockTimeoutError{Migration: "0002_held.up.sql", Timeout: LockTimeout, Err: pgTimeout}

			var step1Attempts atomic.Int32
			step1Done := make(chan error, 1)
			go func() {
				step1Done <- run.RetryVersionTableLockTimeouts(context.Background(), "schema_migrations", func(context.Context) error {
					if int(step1Attempts.Add(1)) <= len(row.step1Pauses) {
						return pgTimeout
					}
					fake.Advance(row.step1Last)
					return nil
				})
			}()
			at := start
			for i, pause := range row.step1Pauses {
				due := at.Add(pause)
				awaitRetryPause(t, fake, step1Done, fmt.Sprintf("step 1's pause of %v after attempt %d", pause, i+1), due)
				if i == len(row.step1Pauses)-1 {
					late.Store(int64(row.step1LateWake))
				}
				fake.Advance(due.Sub(fake.Now()))
				at = due
			}
			if row.step1GivesUp {
				err := testwait.Receive(t, "step 1 to give up after its last pause", step1Done)
				want := len(row.step1Pauses)
				var pgErr *pgconn.PgError
				if got := int(step1Attempts.Load()); got != want || err == nil || !strings.HasPrefix(err.Error(), "after "+attemptsMade(want)+": ") || !errors.As(err, &pgErr) || pgErr != pgTimeout {
					t.Errorf("step 1 made %d attempts and returned %v, want %d attempts and its last lock timeout after %s", got, err, want, attemptsMade(want))
				}
				t.Logf("step 1 returned: %v", err)
				return
			}
			if err := testwait.Receive(t, "step 1 to succeed once the holder ends", step1Done); err != nil {
				t.Fatalf("step 1 returned %v, want nil", err)
			}
			at = at.Add(row.step1Last)

			var step2Attempts atomic.Int32
			step2Done := make(chan error, 1)
			go func() {
				step2Done <- run.RetryLockTimeouts(context.Background(), "0002_held.up.sql", func(context.Context) error {
					step2Attempts.Add(1)
					return lockTimeout
				})
			}()
			type stepOutcome struct {
				done bool
				err  error
				due  time.Time
			}
			var step2Pauses []time.Duration
			var step2Err error
			for {
				outcome := testwait.Until(t, "step 2 to arm its next pause or give up", func() (stepOutcome, bool) {
					select {
					case err := <-step2Done:
						return stepOutcome{done: true, err: err}, true
					default:
					}
					if armed := fake.Armed(); len(armed) > 0 {
						return stepOutcome{due: armed[0]}, true
					}
					return stepOutcome{}, false
				})
				if outcome.done {
					step2Err = outcome.err
					break
				}
				step2Pauses = append(step2Pauses, outcome.due.Sub(at))
				fake.Set(outcome.due)
				at = outcome.due
			}
			if got := step2Attempts.Load(); got != int32(row.step2Attempts) || !slices.Equal(step2Pauses, row.step2Pauses) {
				t.Errorf("step 2 ran %d attempts with pauses %v, want %d with pauses %v", got, step2Pauses, row.step2Attempts, row.step2Pauses)
			}
			if prefix := "after " + attemptsMade(row.step2Attempts) + ": "; step2Err == nil || !strings.HasPrefix(step2Err.Error(), prefix) {
				t.Errorf("step 2 returned %v, want an error starting %q", step2Err, prefix)
			}
			var timedOut *LockTimeoutError
			if !errors.As(step2Err, &timedOut) || timedOut != lockTimeout {
				t.Errorf("step 2 returned %v, in which errors.As does not find %v", step2Err, lockTimeout)
			}
		})
	}
}

func TestATimedOutAttemptsDiagnosisSpendsTheRunsBudget(t *testing.T) {
	t.Parallel()
	const diagnosis = 3 * time.Second
	fake := clocktest.New(time.Unix(0, 0).UTC())
	run := Locking{RetryBudget: 24 * time.Second, Clock: fake, Deadline: giveUp(t)}.ForRun()
	var attempts atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- run.RetryLockTimeouts(context.Background(), "0001_held.up.sql", func(context.Context) error {
			attempts.Add(1)
			return &LockTimeoutError{Migration: "0001_held.up.sql", Timeout: LockTimeout, Err: &pgconn.PgError{Code: pgerrcode.LockNotAvailable},
				diagnose: func(context.Context) []string {
					fake.Advance(diagnosis)
					return []string{"diagnosis of the holder"}
				}}
		})
	}()
	pauses, err := driveRetry(t, fake, done)
	if want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}; attempts.Load() != 4 || !slices.Equal(pauses, want) {
		t.Errorf("the step made %d attempts with pauses %v, want 4 with pauses %v", attempts.Load(), pauses, want)
	}
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) || !strings.HasPrefix(err.Error(), "after "+attemptsMade(4)+": ") || !slices.Equal(timedOut.Diagnoses, []string{"diagnosis of the holder"}) {
		t.Errorf("the step returned %v, want the fourth attempt's *LockTimeoutError, after 4 attempts, with its diagnosis", err)
	}
	if got := run.run.spent; got != 26*time.Second {
		t.Errorf("the run spent %v, want 26s: four diagnoses of 3 s and the pauses of 2 s, 4 s and 8 s", got)
	}
}

func retryTable(l Locking, ctx context.Context, table string, attempt func(context.Context) error) error {
	return l.RetryTableLockTimeouts(ctx, "a vacuum", table, attempt)
}

func awaitRetryPause(t *testing.T, fake *clocktest.Fake, done <-chan error, what string, at time.Time) {
	t.Helper()
	testwait.Until(t, what+" armed for "+at.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		select {
		case err := <-done:
			t.Fatalf("the retry returned before %s: %v", what, err)
		default:
		}
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
}

func driveRetry(t *testing.T, fake *clocktest.Fake, done <-chan error) (pauses []time.Duration, err error) {
	t.Helper()
	for returned := false; !returned; {
		armed := testwait.Until(t, "the retry to arm its next pause or to return", func() ([]time.Time, bool) {
			select {
			case err = <-done:
				returned = true
				return nil, true
			default:
			}
			armed := fake.Armed()
			return armed, len(armed) > 0
		})
		if !returned {
			pause := armed[0].Sub(fake.Now())
			pauses = append(pauses, pause)
			fake.Advance(pause)
		}
	}
	return pauses, err
}

func TestALockingPinsItsTimeoutOnTheMigration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	locking := Locking{}
	t.Run("transactional migration", func(t *testing.T) {
		t.Parallel()
		url := testpg.URL(t)
		conn := connect(t, ctx, url)
		if _, err := conn.Exec(ctx, "create table seen (lock_timeout text, statement_timeout text)"); err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			return locking.Exec(ctx, tx, Migration{Version: 1, Name: "0001_seen.up.sql", SQL: "insert into seen select current_setting('lock_timeout'), current_setting('statement_timeout')"}, nil)
		}); err != nil {
			t.Fatalf("apply the migration: %v", err)
		}
		var seen, statementTimeout string
		if err := conn.QueryRow(ctx, "select lock_timeout, statement_timeout from seen").Scan(&seen, &statementTimeout); err != nil {
			t.Fatalf("read the timeouts the migration ran under: %v", err)
		}
		if seen != "5s" || statementTimeout != "5min" {
			t.Errorf("migration ran under lock_timeout %q and statement_timeout %q, want 5s and 5min", seen, statementTimeout)
		}

		holder, err := connect(t, ctx, url).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "select count(*) from seen"); err != nil {
			t.Fatal(err)
		}
		blocked := Migration{Name: "0002_blocked.up.sql", SQL: "set local lock_timeout = '100ms'; alter table seen add column id int"}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			return locking.Exec(ctx, tx, blocked, nil)
		})
		var timedOut *LockTimeoutError
		var pgErr *pgconn.PgError
		if !errors.As(err, &timedOut) || timedOut.FirstLock || !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable {
			t.Errorf("migration with its own lock_timeout returned %v, want a statement lock timeout with SQLSTATE %s", err, pgerrcode.LockNotAvailable)
		}
	})
	t.Run("concurrent build", func(t *testing.T) {
		t.Parallel()
		conn := connect(t, ctx, testpg.URL(t))
		if _, err := conn.Exec(ctx, `create table things (kind text);
			create function check_build_lock_timeout() returns event_trigger language plpgsql as $fn$
			begin
				if current_setting('lock_timeout') <> '5min' then
					raise exception 'build ran under lock_timeout %', current_setting('lock_timeout');
				end if;
				if current_setting('statement_timeout') <> '0' then
					raise exception 'build ran under statement_timeout %', current_setting('statement_timeout');
				end if;
				if current_setting('maintenance_work_mem') <> '`+IndexBuildMaintenanceWorkMem+`' then
					raise exception 'build ran under maintenance_work_mem %', current_setting('maintenance_work_mem');
				end if;
				if current_setting('max_parallel_maintenance_workers') <> '0' then
					raise exception 'build ran with % parallel maintenance workers', current_setting('max_parallel_maintenance_workers');
				end if;
			end $fn$;
			create event trigger check_build_lock_timeout on ddl_command_start when tag in ('CREATE INDEX') execute function check_build_lock_timeout();
			set lock_timeout = '7s';
			set statement_timeout = '0';
			set maintenance_work_mem = '7MB';
			set max_parallel_maintenance_workers = 3`); err != nil {
			t.Fatal(err)
		}
		if err := locking.ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
			t.Fatalf("ExecNonTransactional: %v", err)
		}
		got := indexState(t, ctx, conn, "things_kind")
		if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
			t.Errorf("things_kind = %+v, want %+v", got, want)
		}
		var restored, restoredStatement, restoredMemory, restoredWorkers string
		if err := conn.QueryRow(ctx, "select current_setting('lock_timeout'), current_setting('statement_timeout'), current_setting('maintenance_work_mem'), current_setting('max_parallel_maintenance_workers')").Scan(&restored, &restoredStatement, &restoredMemory, &restoredWorkers); err != nil || restored != "7s" || restoredStatement != "0" || restoredMemory != "7MB" || restoredWorkers != "3" {
			t.Errorf("after ExecNonTransactional the session's lock_timeout is %q, statement_timeout %q, maintenance_work_mem %q and max_parallel_maintenance_workers %q, %v; want 7s, 0, 7MB and 3, as the session set them", restored, restoredStatement, restoredMemory, restoredWorkers, err)
		}
	})
}

func TestAStatementTimeoutIsNoLockTimeoutAndIsNotRetried(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	runner := connect(t, ctx, testpg.URL(t))
	migration := Migration{Version: 1, Name: "0001_sleep.up.sql", SQL: "set local statement_timeout = '100ms'; select pg_sleep(1)"}
	run := Locking{RetryBudget: threeAttempts, Deadline: giveUp(t)}.ForRun()
	attempts := 0
	err := run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
		attempts++
		return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
			return run.Exec(ctx, tx, migration, nil)
		})
	})
	if attempts != 1 {
		t.Errorf("RetryLockTimeouts ran its attempt %d times, want once: a statement timeout is no lock timeout to try again", attempts)
	}
	var timedOut *LockTimeoutError
	if errors.As(err, &timedOut) {
		t.Fatalf("RetryLockTimeouts = %v, which holds a *LockTimeoutError; want Postgres's statement-timeout cancellation", err)
	}
	const message = "canceling statement due to statement timeout"
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled || pgErr.Message != message {
		t.Fatalf("RetryLockTimeouts = %v, want SQLSTATE %s with the message %q", err, pgerrcode.QueryCanceled, message)
	}
	if !strings.Contains(err.Error(), migration.Name) {
		t.Errorf("RetryLockTimeouts = %v, want it to name %s", err, migration.Name)
	}
}

// A migration that declares a statement bound (Migration.StatementTimeout, read by Load from its
// -- pgmigrate:statement-timeout line) runs its own statements under it: Exec sets it
// transaction-local after its first Pin and its first lock. Its second Pin restores
// MigrationStatementTimeout for the runner's statements after the migration's, its insert of the
// version among them, even when the migration leaves a search_path whose schema shadows
// pg_catalog.set_config. A migration that declares none runs under MigrationStatementTimeout too.
// The session sets a value of its own, 45s, which must be restored after the transaction commits.
func TestExecSetsADeclaredStatementTimeoutOnTheMigrationsStatementsAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const statements = "alter table seen add column note text; insert into seen select current_setting('statement_timeout')"
	for _, row := range []struct {
		name, sql string
		want      string
	}{
		{"a migration that declares 2s", "-- pgmigrate:statement-timeout 2s\n" + statements, "2s"},
		{"a migration that declares 20m", "-- 0001_seen.up.sql\n--\n-- pgmigrate:statement-timeout 20m\n" + statements, "20min"},
		{"a migration that declares 2s and leaves a search_path shadowing set_config",
			"-- pgmigrate:statement-timeout 2s\n" + statements +
				"; create schema decoy; create function decoy.set_config(text, text, boolean) returns text language sql as $$ select 'decoy' $$; " +
				"set local search_path = decoy, pg_catalog",
			"2s"},
		{"a migration that declares none", statements, "5min"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migrations, err := Load(fstest.MapFS{"migrations/0001_seen.up.sql": file(row.sql)}, "migrations")
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			conn := connect(t, ctx, testpg.URL(t))
			if _, err := conn.Exec(ctx, "create table seen (statement_timeout text); set statement_timeout = '45s'"); err != nil {
				t.Fatal(err)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := Exec(ctx, tx, migrations[0], nil); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			var after string
			if err := tx.QueryRow(ctx, "select current_setting('statement_timeout')").Scan(&after); err != nil {
				t.Fatalf("read the transaction's statement_timeout after Exec: %v", err)
			}
			if after != "5min" {
				t.Errorf("after Exec the transaction runs under statement_timeout %q, want 5min, the runner's bound", after)
			}
			var seen string
			if err := tx.QueryRow(ctx, "select statement_timeout from seen").Scan(&seen); err != nil {
				t.Fatalf("read the statement_timeout the migration ran under: %v", err)
			}
			if seen != row.want {
				t.Errorf("the migration's statements ran under statement_timeout %q, want %q", seen, row.want)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			var restored string
			if err := conn.QueryRow(ctx, "select current_setting('statement_timeout')").Scan(&restored); err != nil || restored != "45s" {
				t.Errorf("after commit the session runs under statement_timeout %q, %v; want 45s, the session's own", restored, err)
			}
		})
	}
}

// A Migration built in Go with a StatementTimeout that Postgres cannot take (statementTimeoutRefusal)
// is refused by both Exec and ExecNonTransactional before the transaction or session is pinned, so
// nothing runs and search_path stays as the caller left it. A zero StatementTimeout (no
// declaration) stays allowed in both.
func TestExecAndExecNonTransactionalRefuseAnUnpinnableStatementTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text)"); err != nil {
		t.Fatal(err)
	}
	for _, bound := range []time.Duration{
		500 * time.Microsecond,
		-time.Millisecond,
		1500 * time.Microsecond,
		2147483648 * time.Millisecond,
	} {
		t.Run("Exec/"+bound.String(), func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, "set local search_path = pg_catalog"); err != nil {
				t.Fatal(err)
			}
			err = Exec(ctx, tx, Migration{Name: "0001_note.up.sql", SQL: "create table public.should_not_exist (id int)", StatementTimeout: bound}, nil)
			if !errors.Is(err, errUnpinnableTimeout) {
				t.Fatalf("Exec with StatementTimeout %v returned %v, want errUnpinnableTimeout", bound, err)
			}
			var path string
			if err := tx.QueryRow(ctx, "select current_setting('search_path')").Scan(&path); err != nil {
				t.Fatal(err)
			}
			if path != "pg_catalog" {
				t.Errorf("refused Exec changed search_path to %q, want pg_catalog untouched before Pin", path)
			}
			var table *string
			if err := tx.QueryRow(ctx, "select to_regclass('public.should_not_exist')::text").Scan(&table); err != nil {
				t.Fatal(err)
			}
			if table != nil {
				t.Errorf("refused Exec created table %q", *table)
			}
		})
		t.Run("ExecNonTransactional/"+bound.String(), func(t *testing.T) {
			session := connect(t, ctx, url)
			if _, err := session.Exec(ctx, "set search_path = pg_catalog"); err != nil {
				t.Fatal(err)
			}
			migration := indexMigration()
			migration.StatementTimeout = bound
			err := ExecNonTransactional(ctx, session, migration, nil)
			if !errors.Is(err, errUnpinnableTimeout) {
				t.Fatalf("ExecNonTransactional with StatementTimeout %v returned %v, want errUnpinnableTimeout", bound, err)
			}
			var path string
			if err := session.QueryRow(ctx, "select current_setting('search_path')").Scan(&path); err != nil {
				t.Fatal(err)
			}
			if path != "pg_catalog" {
				t.Errorf("refused ExecNonTransactional changed search_path to %q, want pg_catalog untouched before PinSession", path)
			}
			if got := indexState(t, ctx, session, "things_kind"); got != (relation{}) {
				t.Errorf("refused ExecNonTransactional left things_kind %+v, want no relation", got)
			}
		})
	}
	t.Run("ExecNonTransactional/zero stays allowed", func(t *testing.T) {
		if err := ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
			t.Fatalf("ExecNonTransactional with zero StatementTimeout: %v", err)
		}
		if got := indexState(t, ctx, conn, "things_kind"); got != (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}) {
			t.Errorf("ExecNonTransactional with zero StatementTimeout left things_kind %+v, want a valid index on things", got)
		}
	})
}

func TestAConcurrentBuildKeepsALargerMaintenanceMemory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, `create table things (kind text);
		create function check_build_memory() returns event_trigger language plpgsql as $fn$
		begin
			if current_setting('maintenance_work_mem') <> '2GB' then
				raise exception 'build ran under maintenance_work_mem %', current_setting('maintenance_work_mem');
			end if;
		end $fn$;
		create event trigger check_build_memory on ddl_command_start when tag in ('CREATE INDEX') execute function check_build_memory();
		set maintenance_work_mem = '2GB'`); err != nil {
		t.Fatal(err)
	}
	if err := (Locking{}).ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
		t.Fatalf("ExecNonTransactional: %v", err)
	}
	var restored string
	if err := conn.QueryRow(ctx, "select current_setting('maintenance_work_mem')").Scan(&restored); err != nil || restored != "2GB" {
		t.Errorf("after ExecNonTransactional the session's maintenance_work_mem is %q, %v; want 2GB", restored, err)
	}
}

func TestObserveNamesOnlyAHolderTheLatestReadingsSupport(t *testing.T) {
	t.Parallel()
	named := func(pid uint32) *LockWait {
		return &LockWait{LockType: "relation", Mode: "AccessExclusiveLock", Object: "messages", Holders: []Session{{PID: pid}}}
	}
	empty := func() *LockWait {
		return &LockWait{LockType: "relation", Mode: "AccessExclusiveLock", Object: "messages"}
	}
	otherLock := &LockWait{LockType: "relation", Mode: "AccessExclusiveLock", Object: "asks"}
	otherMode := &LockWait{LockType: "relation", Mode: "ShareLock", Object: "messages"}
	for _, tc := range []struct {
		name     string
		readings []*LockWait
		want     *LockWait
	}{
		{"one empty reading as the cancellation lands keeps the holder", []*LockWait{named(97), empty()}, named(97)},
		{"two empty readings in a row name nobody", []*LockWait{named(97), empty(), empty()}, empty()},
		{"a holder named after a held-back reading replaces it, and the next empty reading is held back again", []*LockWait{named(97), empty(), named(98), empty()}, named(98)},
		{"a holder that takes over replaces the one before it", []*LockWait{named(97), named(98)}, named(98)},
		{"an empty reading of another lock replaces at once", []*LockWait{named(97), otherLock}, otherLock},
		{"an empty reading of another mode on the same table replaces at once", []*LockWait{named(97), otherMode}, otherMode},
		{"a reading of not waiting ends the run, so the next empty one is held back", []*LockWait{named(97), empty(), nil, empty()}, named(97)},
		{"a first reading that names nobody is recorded, so the refusal names the lock", []*LockWait{empty()}, empty()},
		{"a reading of not waiting after a named one keeps it, and the next empty one is held back", []*LockWait{named(97), nil, empty()}, named(97)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w watch
			for _, reading := range tc.readings {
				w.observe(reading)
			}
			if !reflect.DeepEqual(w.wait, tc.want) {
				t.Errorf("after %d readings the watch reports %+v, want %+v", len(tc.readings), w.wait, tc.want)
			}
		})
	}
}

type stallingForwarder struct {
	addr *net.TCPAddr

	mu          sync.Mutex
	stalled     bool
	stallServer bool
	swallowed   bool
	conns       []net.Conn
	closing     bool
	wg          sync.WaitGroup

	held     chan struct{}
	released chan struct{}

	holdRequest     bool
	requestHeld     chan struct{}
	requestReleased chan struct{}
	heldClient      net.Conn
	answer          bytes.Buffer
	otherServerEnds int
}

func (f *stallingForwarder) holdNextRequest() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdRequest = true
	f.requestHeld, f.requestReleased = make(chan struct{}), make(chan struct{})
	return f.requestHeld
}

func (f *stallingForwarder) releaseRequest() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.requestReleased != nil {
		close(f.requestReleased)
		f.requestReleased = nil
	}
}

func (f *stallingForwarder) heldAnswer() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bytes.Clone(f.answer.Bytes())
}

func (f *stallingForwarder) serverEndsBesideTheHeld() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.otherServerEnds
}

func (f *stallingForwarder) stall() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalled = true
}

func (f *stallingForwarder) stallResponses() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stallServer = true
}

func (f *stallingForwarder) holdResponses() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held, f.released = make(chan struct{}), make(chan struct{})
	return f.held
}

func (f *stallingForwarder) releaseResponses() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.released != nil {
		close(f.released)
		f.held, f.released = nil, nil
	}
}

func (f *stallingForwarder) route(cfg *pgx.ConnConfig) {
	cfg.Host, cfg.Port = f.addr.IP.String(), uint16(f.addr.Port)
	cfg.TLSConfig, cfg.Fallbacks = nil, nil
}

func (f *stallingForwarder) holding() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.swallowed
}

func (f *stallingForwarder) track(conn net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closing {
		conn.Close()
		return false
	}
	f.conns = append(f.conns, conn)
	return true
}

func (f *stallingForwarder) pump(dst, src net.Conn, fromServer bool) {
	defer f.wg.Done()
	client := src
	if fromServer {
		client = dst
		defer func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			if client != f.heldClient {
				f.otherServerEnds++
			}
		}()
	}
	buf := make([]byte, 16*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			f.mu.Lock()
			halted := f.stalled || (fromServer && f.stallServer)
			if halted {
				f.swallowed = true
			}
			var released chan struct{}
			if fromServer && f.released != nil {
				released = f.released
				select {
				case <-f.held:
				default:
					close(f.held)
				}
			}
			if !fromServer && f.holdRequest {
				f.holdRequest, f.heldClient = false, client
				released = f.requestReleased
				close(f.requestHeld)
			}
			if fromServer && client == f.heldClient {
				f.answer.Write(buf[:n])
			}
			f.mu.Unlock()
			if halted {
				return
			}
			if released != nil {
				<-released
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func startForwarder(t *testing.T, dsn string) *stallingForwarder {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	network, address := pgconn.NetworkAddress(config.Host, config.Port)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &stallingForwarder{addr: listener.Addr().(*net.TCPAddr)}
	t.Cleanup(func() {
		listener.Close()
		f.releaseResponses()
		f.releaseRequest()
		f.mu.Lock()
		f.closing = true
		for _, conn := range f.conns {
			conn.Close()
		}
		f.mu.Unlock()
		testwait.Returns(t, "the forwarder's goroutines to end once its listener and connections are closed", f.wg.Wait)
	})
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if !f.track(client) {
				return
			}
			server, err := net.Dial(network, address)
			if err != nil {
				t.Errorf("dial the test database: %v", err)
				client.Close()
				return
			}
			if !f.track(server) {
				return
			}
			f.wg.Add(2)
			go f.pump(server, client, false)
			go f.pump(client, server, true)
		}
	}()
	return f
}

type stallAtTheCleanup struct {
	forwarder *stallingForwarder

	mu    sync.Mutex
	armed bool
	seen  bool
	reads <-chan struct{}
}

func (s *stallAtTheCleanup) arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = true
}

func (s *stallAtTheCleanup) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case !s.armed:
	case !s.seen:
		s.seen, s.reads = true, ctx.Done()
	case ctx.Done() != s.reads:
		s.forwarder.stall()
	}
	return ctx
}

func (s *stallAtTheCleanup) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testpg.URL(t)
	holder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	var pid uint32
	if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read the holder's pid: %v", err)
	}

	forwarder := startForwarder(t, dsn)
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	forwarder.route(config)
	tracer := &stallAtTheCleanup{forwarder: forwarder}
	config.Tracer = tracer
	dial := func(ctx context.Context) (*pgx.Conn, func(), error) {
		conn, err := pgx.ConnectConfig(ctx, config)
		if err == nil {
			tracer.arm()
		}
		return conn, nil, err
	}

	const bound = 3 * time.Second
	fake := clocktest.New(time.Unix(0, 0).UTC())
	done := make(chan []string, 1)
	go func() { done <- diagnoseHolders(ctx, fake, clock.Deadline{}, dial, []Session{{PID: pid}}) }()
	testwait.Until(t, "the forwarder to hold the bytes of the diagnosis's cleanup", func() (bool, bool) {
		held := forwarder.holding()
		if !held {
			select {
			case diagnoses := <-done:
				t.Fatalf("diagnoseHolders returned %q and the forwarder had swallowed nothing: the cleanup was never held open, so this row says nothing about its bound", diagnoses)
			default:
			}
		}
		return held, held
	})
	now, armed := fake.Now(), fake.Armed()
	if !slices.ContainsFunc(armed, func(deadline time.Time) bool { return !deadline.After(now.Add(bound)) }) {
		t.Fatalf("with the cleanup held, the fake clock holds the deadlines %v, none within %v of its moment %v: the cleanup waits on a transport that passes nothing with no bound of %v", armed, bound, now, bound)
	}
	fake.Advance(bound)
	diagnoses := testwait.Receive(t, "diagnoseHolders to return once the fake clock has passed its cleanup's bound", done)
	if !forwarder.holding() {
		t.Fatalf("diagnoseHolders returned and the forwarder had swallowed nothing: the cleanup was never held open, so this row says nothing about its bound")
	}
	want := fmt.Sprintf("diagnosis of pid %d, read when refused: ", pid)
	if len(diagnoses) != 1 || !strings.HasPrefix(diagnoses[0], want) {
		t.Fatalf("diagnoseHolders returned %q, want one diagnosis starting %q", diagnoses, want)
	}
}

func TestExecReadsAMigrationUnderItsTextSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const backslashBeforeQuote = `insert into r values ('a\'');insert into r values ($$x$$);--')`
	const backslashBeforeQuoteValue = `a\');insert into r values ($$x$$);--`
	const backslashAfterNonASCII = `insert into r values (E'Á\');insert into r values ($$x$$);--')`
	const backslashAfterNonASCIIValue = `Á');insert into r values ($$x$$);--`
	const escapedQuote = `insert into r values (E'a\'')`
	const escapedQuoteValue = `a'`
	sessionSet := func(set string) func(*testing.T, string) *pgx.Conn {
		return func(t *testing.T, url string) *pgx.Conn {
			conn := connect(t, ctx, url)
			if _, err := conn.Exec(ctx, set); err != nil {
				t.Fatalf("%s: %v", set, err)
			}
			return conn
		}
	}
	for _, row := range []struct {
		name           string
		runner         func(t *testing.T, url string) *pgx.Conn
		setting, value string
		sql, want      string
	}{
		{"a session set of standard_conforming_strings off", sessionSet("set standard_conforming_strings = off"), "standard_conforming_strings", "off", backslashBeforeQuote, backslashBeforeQuoteValue},
		{"a connection option of standard_conforming_strings off", func(t *testing.T, url string) *pgx.Conn {
			config, err := pgx.ParseConfig(url)
			if err != nil {
				t.Fatalf("parse the test database's URL: %v", err)
			}
			config.RuntimeParams["options"] = "-c standard_conforming_strings=off"
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatalf("connect with standard_conforming_strings off: %v", err)
			}
			t.Cleanup(func() { conn.Close(context.Background()) })
			return conn
		}, "standard_conforming_strings", "off", backslashBeforeQuote, backslashBeforeQuoteValue},
		{"a database default of standard_conforming_strings off", func(t *testing.T, url string) *pgx.Conn {
			config, err := pgx.ParseConfig(url)
			if err != nil {
				t.Fatalf("parse the test database's URL: %v", err)
			}
			if _, err := connect(t, ctx, url).Exec(ctx, "alter database "+pgx.Identifier{config.Database}.Sanitize()+" set standard_conforming_strings = off"); err != nil {
				t.Fatalf("set the database's default: %v", err)
			}
			return connect(t, ctx, url)
		}, "standard_conforming_strings", "off", backslashBeforeQuote, backslashBeforeQuoteValue},
		{"a session set of client_encoding SJIS", sessionSet("set client_encoding = 'SJIS'"), "client_encoding", "SJIS", backslashAfterNonASCII, backslashAfterNonASCIIValue},
		{"a session set of backslash_quote off", sessionSet("set backslash_quote = off"), "backslash_quote", "off", escapedQuote, escapedQuoteValue},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := parseTree(row.sql)
			if err != nil {
				t.Fatalf("libpg_query refused %q: %v", row.sql, err)
			}
			statements, ok := statementsOf(row.sql, tree)
			if !ok || len(statements) != 1 {
				t.Fatalf("libpg_query read %d statements (ok %v), want one", len(statements), ok)
			}
			var parsed []string
			stringConstants(statements[0], &parsed)
			if !reflect.DeepEqual(parsed, []string{row.want}) {
				t.Fatalf("libpg_query read the string constants %q, want %q", parsed, row.want)
			}

			url := testpg.URL(t)
			readerConfig, err := pgx.ParseConfig(url)
			if err != nil {
				t.Fatalf("parse the test database's URL: %v", err)
			}
			readerConfig.RuntimeParams["client_encoding"] = "UTF8"
			reader, err := pgx.ConnectConfig(ctx, readerConfig)
			if err != nil {
				t.Fatalf("connect the reader: %v", err)
			}
			t.Cleanup(func() { reader.Close(context.Background()) })
			if _, err := reader.Exec(ctx, "create table r (v text)"); err != nil {
				t.Fatal(err)
			}

			runner := row.runner(t, url)
			carries := func(when string) {
				t.Helper()
				var value string
				if err := runner.QueryRow(ctx, "select current_setting($1)", row.setting).Scan(&value); err != nil || value != row.value {
					t.Fatalf("%s, the runner's connection has %s = %q, %v; want %q", when, row.setting, value, err, row.value)
				}
			}
			carries("before Exec")
			tx, err := runner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := Exec(ctx, tx, Migration{Version: 1, Name: "0001_r.up.sql", SQL: row.sql}, nil); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			carries("after the commit")

			rows, err := reader.Query(ctx, "select v from r")
			if err != nil {
				t.Fatal(err)
			}
			stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored, parsed) {
				t.Fatalf("r holds %q, want %q, the one constant libpg_query read", stored, parsed)
			}
		})
	}
}

func TestExecResolvesNamesUnderTheValuesResetGives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	admin := connect(t, ctx, url)
	var superuser bool
	if err := admin.QueryRow(ctx, "select rolsuper from pg_roles where rolname = session_user").Scan(&superuser); err != nil {
		t.Fatalf("ask the server whether the test database's login is a superuser: %v", err)
	}
	group, other, login := config.Database+"_group", config.Database+"_other", config.Database+"_login"
	if _, err := admin.Exec(ctx, "create role "+group+"; create role "+other+" in role "+group+"; create role "+login+" login password 'exec-test' in role "+group+"; "+
		"grant "+group+" to current_user with set true; "+
		"create schema x; create table seen (search_path text, current_user_name text, session_user_name text); grant insert on seen to public"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop role "+other+", "+login+", "+group); err != nil {
			t.Errorf("drop the test's roles: %v", err)
		}
	})
	type names struct{ searchPath, currentUser, sessionUser string }
	read := func(t *testing.T, conn *pgx.Conn) names {
		t.Helper()
		var got names
		if err := conn.QueryRow(ctx, "select current_setting('search_path'), current_user::text, session_user::text").Scan(&got.searchPath, &got.currentUser, &got.sessionUser); err != nil {
			t.Fatalf("read search_path, current_user and session_user: %v", err)
		}
		return got
	}
	for _, row := range []struct {
		name      string
		user      string
		set       string
		superuser bool
	}{
		{"a session set of search_path", "", "set search_path = x", false},
		{"a set role", "", "set role " + group, false},
		{"a set session authorization", "", "set session authorization " + other, true},
		{"all three", "", "set session authorization " + other + "; set role " + group + "; set search_path = x", true},
		{"a set role and a set of search_path on a login that is no superuser", login, "set role " + group + "; set search_path = x", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.superuser && !superuser {
				testdb.SkipOutsideCI(t, "%q needs the test database's login, %s, to be a superuser, which the server says it is not (rolsuper): Postgres lets only a superuser's session set session authorization", row.set, config.User)
			}
			runnerConfig := config.Copy()
			if row.user != "" {
				runnerConfig.User, runnerConfig.Password = row.user, "exec-test"
			}
			runner, err := pgx.ConnectConfig(ctx, runnerConfig)
			if err != nil {
				t.Fatalf("connect the runner: %v", err)
			}
			t.Cleanup(func() { runner.Close(context.Background()) })
			reset := read(t, runner)
			if _, err := runner.Exec(ctx, row.set); err != nil {
				t.Fatalf("%s: %v", row.set, err)
			}
			changed := read(t, runner)
			if changed == reset {
				t.Fatalf("%s changed none of search_path, current_user and session_user (%+v), so the row proves nothing", row.set, changed)
			}
			tx, err := runner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := Exec(ctx, tx, Migration{Version: 1, Name: "0001_seen.up.sql", SQL: "insert into public.seen select current_setting('search_path'), current_user, session_user"}, nil); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if after := read(t, runner); after != changed {
				t.Fatalf("after the commit the runner's connection has %+v, want %+v, as the row set it", after, changed)
			}
			var seen names
			if err := admin.QueryRow(ctx, "delete from seen returning search_path, current_user_name, session_user_name").Scan(&seen.searchPath, &seen.currentUser, &seen.sessionUser); err != nil {
				t.Fatalf("read what the migration ran under: %v", err)
			}
			if seen != reset {
				t.Errorf("the migration ran under %+v, want %+v, the values that RESET gives", seen, reset)
			}
		})
	}
}

const triggerMigrationWait = 500 * time.Millisecond

func triggerMigration(table string) Migration {
	return Migration{
		Version: 1,
		Name:    "0001_" + table + "_trigger.up.sql",
		SQL: fmt.Sprintf(`set local lock_timeout = '%[2]dms';
create or replace function %[1]s_noop() returns trigger language plpgsql as $$ begin return new; end $$;
create trigger %[1]s_noop_trg after insert on %[1]s for each statement execute function %[1]s_noop();`, table, triggerMigrationWait.Milliseconds()),
	}
}

const threeAttempts = 10 * time.Second

func retryExec(t testing.TB, ctx context.Context, locking Locking, runner *pgx.Conn, migration Migration) (done <-chan error, attemptEnded <-chan struct{}) {
	t.Helper()
	failed := make(chan struct{}, 3)
	done = goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return locking.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
			err := pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
				return locking.Exec(ctx, tx, migration, nil)
			})
			if err != nil {
				select {
				case failed <- struct{}{}:
				case <-ctx.Done():
				}
			}
			return err
		})
	})
	return done, failed
}

const retriesPastTheGiveUp = 1000 * time.Hour

func TestAFirstLockOutwaitsAHolderThatEndsWithinItsRetries(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	observer := connect(t, ctx, url)
	if _, err := runner.Exec(ctx, "create table held (id integer)"); err != nil {
		t.Fatal(err)
	}
	holderConn := connect(t, ctx, url)
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table held in share update exclusive mode"); err != nil {
		t.Fatal(err)
	}
	runnerPID := runner.PgConn().PID()
	var deadlockTimeoutMS int64
	if err := observer.QueryRow(ctx, `select (extract(epoch from current_setting('deadlock_timeout')::interval) * 1000)::bigint`).Scan(&deadlockTimeoutMS); err != nil {
		t.Fatal(err)
	}
	deadlockTimeout := time.Duration(deadlockTimeoutMS) * time.Millisecond
	if deadlockTimeout <= triggerMigrationWait || deadlockTimeout >= FirstLockTimeout {
		t.Fatalf("this server's deadlock_timeout is %s; this row needs one longer than the migration's own wait (%s) and shorter than FirstLockTimeout (%s), the window in which a first lock's wait can be read", deadlockTimeout, triggerMigrationWait, FirstLockTimeout)
	}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	done, attemptEnded := retryExec(t, ctx, Locking{RetryBudget: retriesPastTheGiveUp, Clock: fake}, runner, triggerMigration("held"))
	firstLockWaits := func() bool {
		var waiting bool
		if err := observer.QueryRow(ctx, `select exists(select 1 from pg_locks
			where pid = $1 and relation = 'held'::regclass and mode = 'ShareUpdateExclusiveLock'
			and not granted and clock_timestamp() - waitstart > current_setting('deadlock_timeout')::interval)`, runnerPID).Scan(&waiting); err != nil {
			if ctx.Err() != nil {
				return false
			}
			t.Fatal(err)
		}
		return waiting
	}
	released := false
	var runErr error
	pause := LockTimeoutRetryPause
	for n := 1; ; n++ {
		returned := false
		testwait.Until(t, fmt.Sprintf("attempt %d to end, or RetryLockTimeouts to return", n), func() (string, bool) {
			select {
			case runErr = <-done:
				returned = true
				return "returned", true
			case <-attemptEnded:
				return "ended", true
			default:
			}
			if !released && firstLockWaits() {
				released = true
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if released {
				return "the holder released, the attempt running", false
			}
			return "no first lock seen waiting past deadlock_timeout", false
		})
		if returned {
			break
		}
		awaitRetryPause(t, fake, done, fmt.Sprintf("the pause after attempt %d", n), fake.Now().Add(pause))
		fake.Advance(pause)
		pause = nextPause(pause)
	}
	if !released {
		t.Fatalf("no attempt's first lock was seen waiting for the holder past deadlock_timeout, so the holder was never released; RetryLockTimeouts + Exec = %v", runErr)
	}
	if runErr != nil {
		t.Fatalf("RetryLockTimeouts + Exec = %v, want nil once the autovacuum-like holder was released during an attempt's first-lock wait", runErr)
	}
	var triggerExists bool
	if err := runner.QueryRow(ctx, `select exists(select 1 from pg_trigger where tgname = 'held_noop_trg' and tgrelid = 'held'::regclass)`).Scan(&triggerExists); err != nil {
		t.Fatal(err)
	}
	if !triggerExists {
		t.Error("held_noop_trg does not exist after RetryLockTimeouts returned nil")
	}
}

func TestARefusedLockIsTriedAgainSoonAndAWaitThatRanOutLater(t *testing.T) {
	t.Parallel()
	refused := &pgconn.PgError{Code: pgerrcode.LockNotAvailable, Message: `could not obtain lock on relation "held"`}
	waited := &pgconn.PgError{Code: pgerrcode.LockNotAvailable, Message: "canceling statement due to lock timeout"}
	refusedAfterAWait := &LockTimeoutError{Err: refused, Wait: &LockWait{}}
	ends := []error{refused, refused, waited, &LockTimeoutError{Err: refused}, &pgconn.PgError{Code: pgerrcode.DeadlockDetected}, refused, refusedAfterAWait, refused, nil}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	done := make(chan error, 1)
	go func() {
		n := 0
		done <- retryTable(Locking{Clock: fake}, context.Background(), "held", func(context.Context) error {
			n++
			return ends[n-1]
		})
	}()
	pauses, err := driveRetry(t, fake, done)
	short := LockRefusedRetryPause
	if want := []time.Duration{short, short, 2 * time.Second, short, 4 * time.Second, short, 8 * time.Second, short}; err != nil || !slices.Equal(pauses, want) {
		t.Errorf("the retry paused %v and returned %v, want the pauses %v and no error", pauses, err, want)
	}
}

// TestAMigrationThatLosesADeadlockRunsAgain closes the circle in one order: the migration holds first and stops at an
// advisory lock until the save waits for first, and only then asks for second, which the save holds. The save's own
// deadlock check comes an hour later, so the migration's finds the circle and Postgres ends the migration's attempt.
func TestAMigrationThatLosesADeadlockRunsAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	runner, saver, observer := connect(t, ctx, url), connect(t, ctx, url), connect(t, ctx, url)
	if _, err := observer.Exec(ctx, "create table first (id integer); create table second (id integer); select pg_advisory_lock(1)"); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	done, attemptEnded := retryExec(t, ctx, Locking{Timeout: time.Hour, Clock: fake}, runner, Migration{Version: 1, Name: "0001_circle.up.sql", SQL: `
		set local deadlock_timeout = '10ms';
		lock table first in exclusive mode;
		select pg_advisory_xact_lock(1);
		lock table second in exclusive mode;
		alter table first add column seen integer;`})
	holds := func(what string, conn *pgx.Conn, granted bool) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			var seen bool
			if err := observer.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and relation = 'first'::regclass
				and mode in ('ExclusiveLock', 'RowExclusiveLock') and granted = $2)`, conn.PgConn().PID(), granted).Scan(&seen); err != nil {
				t.Fatal(err)
			}
			return "not seen in pg_locks", seen
		})
	}
	holds("the migration to hold first", runner, true)
	saved := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, saver, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "set local deadlock_timeout = '1h'; insert into second values (1); insert into first values (1)")
			return err
		})
	})
	holds("the save to wait for first", saver, false)
	if _, err := observer.Exec(ctx, "select pg_advisory_unlock(1)"); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the migration's first attempt to lose the deadlock", attemptEnded)
	if err := testwait.Receive(t, "the save to end", saved); err != nil {
		t.Fatalf("the save returned %v, want it kept", err)
	}
	awaitRetryPause(t, fake, done, "the pause after the lost deadlock", fake.Now().Add(LockTimeoutRetryPause))
	fake.Advance(LockTimeoutRetryPause)
	if err := testwait.Receive(t, "the migration's second attempt", done); err != nil {
		t.Fatalf("the migration after a lost deadlock = %v, want it applied", err)
	}
	var inFirst, inSecond int
	if err := observer.QueryRow(ctx, `select (select count(*) from first where seen is null), (select count(*) from second)`).Scan(&inFirst, &inSecond); err != nil || inFirst != 1 || inSecond != 1 {
		t.Fatalf("the save's rows after the migration = %d and %d, %v; want 1 and 1", inFirst, inSecond, err)
	}
}

// TestARefusedLockNamesNoHolderOfAnEarlierWait lets the migration wait for first until the lock watch has read that wait,
// and get it, before it is refused second. The session that held first is then not the one to end.
func TestARefusedLockNamesNoHolderOfAnEarlierWait(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	runner, observer := connect(t, ctx, url), connect(t, ctx, url)
	if _, err := observer.Exec(ctx, "create table first (id integer); create table second (id integer)"); err != nil {
		t.Fatal(err)
	}
	write := func(table string) (uint32, pgx.Tx) {
		t.Helper()
		conn := connect(t, ctx, url)
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "insert into "+table+" values (1)"); err != nil {
			t.Fatal(err)
		}
		return conn.PgConn().PID(), tx
	}
	firstPID, firstWrite := write("first")
	write("second")
	observed := make(chan error, 1)
	tracer := &watchQueryTracer{onEnd: func(sql string, err error) {
		if sql == lockWaitQuery {
			select {
			case observed <- err:
			default:
			}
		}
	}}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	locking := Locking{Timeout: time.Hour, Clock: fake, WatchConn: preOpenedWatchConn(t, ctx, url, 3, tracer)}
	done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
			return locking.Exec(ctx, tx, Migration{Version: 1, Name: "0001_both.up.sql", SQL: `
				lock table first in share row exclusive mode;
				lock table second in share row exclusive mode nowait;`}, nil)
		})
	})
	testwait.Until(t, "the migration to wait for first", func() (string, bool) {
		var waiting bool
		if err := observer.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and relation = 'first'::regclass
			and mode = 'ShareRowExclusiveLock' and not granted and waitstart is not null)`, runner.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return "not seen in pg_locks", waiting
	})
	reading := fake.Now().Add(watchInterval(time.Hour))
	fake.AwaitArmedAt(t, "the watch's first reading", reading)
	fake.Set(reading)
	if err := testwait.Receive(t, "the watch to read the wait for first", observed); err != nil {
		t.Fatalf("read the wait for first: %v", err)
	}
	if err := firstWrite.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err := testwait.Receive(t, "the migration to be refused second", done)
	var refused *LockTimeoutError
	if !errors.As(err, &refused) || refused.Wait == nil {
		t.Fatalf("the migration = %v, want a *LockTimeoutError that holds the wait for first", err)
	}
	DiagnoseLockTimeout(ctx, err)
	if pid := fmt.Sprintf("pid %d", firstPID); len(refused.Diagnoses) != 0 || strings.Contains(err.Error(), pid) {
		t.Errorf("the refusal names %s, which held first and has let it go: %v", pid, err)
	}
}

// TestALockStatementWithNowaitWaitsForAVacuumOnEachOfItsTables holds the second table as a vacuum does. NOWAIT alone
// would refuse every attempt; the first lock waits, long enough for Postgres to cancel a routine autovacuum.
func TestALockStatementWithNowaitWaitsForAVacuumOnEachOfItsTables(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	runner, holder, observer := connect(t, ctx, url), connect(t, ctx, url), connect(t, ctx, url)
	if _, err := observer.Exec(ctx, "create table first (id integer); create table second (id integer)"); err != nil {
		t.Fatal(err)
	}
	vacuum, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vacuum.Rollback(context.Background()) })
	if _, err := vacuum.Exec(ctx, "lock table second in share update exclusive mode"); err != nil {
		t.Fatal(err)
	}
	if FirstLockTimeout <= time.Second {
		t.Fatalf("FirstLockTimeout is %s, want it above deadlock_timeout's 1s, after which Postgres cancels an autovacuum that a lock waits for", FirstLockTimeout)
	}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	done, attemptEnded := retryExec(t, ctx, Locking{Timeout: time.Hour, Clock: fake}, runner, Migration{Version: 1, Name: "0001_both.up.sql", SQL: `
		lock table only public.first, only public.second in share row exclusive mode nowait;
		alter table first add column seen integer;`})
	pause := LockTimeoutRetryPause
	tryAgainAfterALostFirstLock := func() {
		select {
		case <-attemptEnded:
		default:
		}
		if slices.ContainsFunc(fake.Armed(), fake.Now().Add(pause).Equal) {
			fake.Advance(pause)
			pause = nextPause(pause)
		}
	}
	testwait.Until(t, "the first lock to wait for the vacuum on second", func() (string, bool) {
		tryAgainAfterALostFirstLock()
		var waiting bool
		if err := observer.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and relation = 'second'::regclass
			and mode = 'ShareUpdateExclusiveLock' and not granted)`, runner.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return "no waiting first lock in pg_locks", waiting
	})
	if err := vacuum.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the migration to end after the vacuum", func() (string, bool) {
		tryAgainAfterALostFirstLock()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("the migration beside a vacuum that ended = %v, want it applied", err)
			}
			return "", true
		default:
			return "not ended", false
		}
	})
}

func TestALeadingAccessShareNowaitFencesBeforeFirstLocks(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	holderConn := connect(t, ctx, url)
	runner := connect(t, ctx, url)
	if _, err := holderConn.Exec(ctx, `
		create table projection (id integer);
		create table source_nodes (id integer);
		create table source_tuples (id integer);
		create function truncate_projection() returns trigger language plpgsql as $$
		begin
			truncate projection;
			return null;
		end
		$$;
		create trigger project_truncate after truncate on source_tuples
			for each statement execute function truncate_projection();
		insert into source_tuples values (1);
		insert into projection values (1);`); err != nil {
		t.Fatal(err)
	}
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `set local lock_timeout = '500ms';
		lock table source_tuples in access exclusive mode;
		lock table projection in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}

	migration := Migration{Name: "0001_projection.up.sql", Version: 1, SQL: `
		/* Source fence; commas and semicolons in this comment are inert. */
		LOCK TABLE public.source_nodes, public.source_tuples
			IN ACCESS /* read-compatible */ SHARE MODE NOWAIT;
		alter table projection add column migrated boolean not null default true;
	`}
	locking := Locking{Timeout: 500 * time.Millisecond}
	err = pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
		return locking.Exec(ctx, tx, migration, nil)
	})
	var refusal *LockTimeoutError
	var pgErr *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.FirstLock || refusal.Wait != nil ||
		!errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable || !refusedAtOnce(err) ||
		!(strings.HasSuffix(pgErr.Message, `"public.source_tuples"`) || strings.HasSuffix(pgErr.Message, `"source_tuples"`)) {
		t.Errorf("runner returned %v, want NOWAIT refusal on source_tuples before inferred preflight", err)
	}

	if _, err := holder.Exec(ctx, "truncate source_tuples"); err != nil {
		t.Fatalf("truncate after the refusal: %v", err)
	}
	var rows int
	if err := holder.QueryRow(ctx, "select count(*) from projection").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("old trigger left %d rows after truncate, want 0: %v", rows, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if err := pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
		if err := locking.Exec(ctx, tx, migration, nil); err != nil {
			return err
		}
		var modes []string
		if err := tx.QueryRow(ctx, `
			select coalesce(array_agg(mode order by relation, mode), '{}')
			from pg_locks
			where pid = pg_backend_pid() and locktype = 'relation' and granted
			  and relation in ('source_nodes'::regclass, 'source_tuples'::regclass)`).Scan(&modes); err != nil {
			return err
		}
		if want := []string{"AccessShareLock", "AccessShareLock"}; !slices.Equal(modes, want) {
			t.Errorf("source lock modes on retry = %v, want %v", modes, want)
		}
		var inferred bool
		if err := tx.QueryRow(ctx, `select exists (
			select from pg_locks where pid = pg_backend_pid() and granted
			  and relation = 'projection'::regclass and mode = 'ShareUpdateExclusiveLock'
		)`).Scan(&inferred); err != nil || !inferred {
			t.Errorf("projection held its inferred first lock = %t, want true: %v", inferred, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("retry after release: %v", err)
	}
	var migrated bool
	if err := runner.QueryRow(ctx, "select migrated from projection where id = 1").Scan(&migrated); err != nil || !migrated {
		t.Errorf("retry preserved the original row with migrated = %t, want true: %v", migrated, err)
	}
}

func TestLeadingAccessShareNowaitOnlyConsumesTheFirstStatement(t *testing.T) {
	t.Parallel()
	const first = `/* ; */ LoCk TABLE public."a;b", ONLY other IN ACCESS SHARE MODE NOWAIT;`
	for _, row := range []struct{ sql, prefix string }{
		{first + "\n" + first, first},
		{strings.TrimSuffix(first, ";"), strings.TrimSuffix(first, ";")},
		{`select $$` + first + `$$; ` + first, ""},
		{`set local lock_timeout = '500ms'; ` + first, ""},
		{`lock table source in access share mode; ` + first, ""},
		{`lock table source in share row exclusive mode nowait; ` + first, ""},
	} {
		if got := row.sql[:leadingAccessShareNowait(row.sql)]; got != row.prefix {
			t.Errorf("leading lock of %q = %q, want %q", row.sql, got, row.prefix)
		}
	}
}

func TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	observer := connect(t, ctx, url)
	if _, err := runner.Exec(ctx, "create table held (id integer)"); err != nil {
		t.Fatal(err)
	}
	holderConfig, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	holderConfig.RuntimeParams["application_name"] = "autovacuum_like_holder"
	holderConn, err := pgx.ConnectConfig(ctx, holderConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holderConn.Close(context.Background()) })
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table held in share update exclusive mode"); err != nil {
		t.Fatal(err)
	}
	migration := triggerMigration("held")
	fake := clocktest.New(time.Unix(0, 0).UTC())
	readings := &lockWaitReadings{}
	watchConn := preOpenedWatchConn(t, ctx, url, 6, readings)
	timers := &timersOf{Fake: fake}
	done, attemptEnded := retryExec(t, ctx, Locking{RetryBudget: threeAttempts, Clock: timers, WatchConn: watchConn}, runner, migration)
	runnerPID := runner.PgConn().PID()
	tick := watchInterval(FirstLockTimeout)
	var returned [3]int32
	for n := 1; n <= 3; n++ {
		returnedBefore := readings.returned.Load()
		waited := testwait.Until(t, fmt.Sprintf("attempt %d to wait for a lock on held, or to end", n), func() (bool, bool) {
			select {
			case <-attemptEnded:
				return false, true
			default:
			}
			select {
			case err := <-done:
				t.Fatalf("the retry returned before attempt %d waited: %v", n, err)
			default:
			}
			var waiting bool
			if err := observer.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and relation = 'held'::regclass)`, runnerPID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting
		})

		ended := !waited
		for moved := 0; moved < firstLockTicks && !ended; moved++ {
			next := fake.Now().Add(tick)
			ended = testwait.Until(t, fmt.Sprintf("attempt %d's lock watch to arm its tick for %s, or the attempt to end", n, next.Format(time.RFC3339Nano)), func() (bool, bool) {
				select {
				case <-attemptEnded:
					return true, true
				default:
				}
				return false, slices.ContainsFunc(fake.Armed(), next.Equal)
			})
			if !ended {
				fake.Advance(tick)
			}
		}
		if !ended {
			testwait.Receive(t, fmt.Sprintf("attempt %d to return", n), attemptEnded)
		}
		returned[n-1] = readings.returned.Load() - returnedBefore
		if n < 3 {
			pause := LockTimeoutRetryPause << (n - 1)
			awaitRetryPause(t, fake, done, fmt.Sprintf("the pause after attempt %d", n), fake.Now().Add(pause))
			fake.Advance(pause)
		}
	}
	err = testwait.Receive(t, "RetryLockTimeouts to give up after its last attempt", done)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError", err)
	}
	if want := "after 3 attempts: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("error %q does not start with %q", err, want)
	}
	if timedOut.Timeout != 2*time.Second {
		t.Errorf("first lock timeout = %v, want 2s", timedOut.Timeout)
	}
	if !timedOut.FirstLock {
		t.Errorf("timedOut.FirstLock = false, want true")
	}
	for _, want := range []string{migration.Name, "(the first lock's " + FirstLockTimeout.String() + ")"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if made := timers.madeOf(tick); made != 3 {
		t.Errorf("the lock watches of the 3 attempts armed %d timers of the first lock's interval (%v), want one each: a watch arms its first tick as its attempt starts, whatever the database's speed", made, tick)
	}
	if returned[2] == 0 {
		requireNoWaitRead(t, timedOut, fmt.Sprintf("Postgres ended attempt 3's first lock (the first lock's %v, on the wall clock)", FirstLockTimeout))
		return
	}
	if timedOut.Wait == nil {
		t.Errorf("a reading of attempt 3's lock watch returned the runner's wait, and the error names none: %v", err)
		return
	}
	wants := []string{"ShareUpdateExclusiveLock on held "}
	if fromDequeueReading(timedOut.Wait, returned[2]) {
		t.Logf("attempt 3's one returning reading named the wait with no holder, as one taken as Postgres dequeued the runner does")
	} else {
		holderPID := fmt.Sprintf("pid %d", holderConn.PgConn().PID())
		wants = append(wants, holderPID, `application "autovacuum_like_holder"`, "diagnosis of "+holderPID)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func requireNoWaitRead(t *testing.T, timedOut *LockTimeoutError, before string) {
	t.Helper()
	if timedOut.Wait != nil || timedOut.Diagnoses != nil {
		t.Errorf("the error's wait is %+v and its diagnoses %q, which no reading returned", timedOut.Wait, timedOut.Diagnoses)
	}
	if timedOut.WatchErr != nil {
		t.Errorf("the error names no wait, with watch error %v: a reading the watch's stop cancels is dropped with no error", timedOut.WatchErr)
	}
	if want := "the lock watch did not see which lock"; !strings.Contains(timedOut.Error(), want) {
		t.Errorf("error %q names no wait and lacks %q", timedOut, want)
	}
	t.Logf("the trace saw no reading return the wait before %s", before)
}

func fromDequeueReading(wait *LockWait, returned int32) bool {
	return wait != nil && len(wait.Holders) == 0 && returned == 1
}

const firstLockTicks = 5

type timersOf struct {
	*clocktest.Fake
	mu   sync.Mutex
	made []time.Duration
}

func (c *timersOf) NewTimer(d time.Duration) clock.Timer {
	c.mu.Lock()
	c.made = append(c.made, d)
	c.mu.Unlock()
	return c.Fake.NewTimer(d)
}

func (c *timersOf) madeOf(d time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, made := range c.made {
		if made == d {
			n++
		}
	}
	return n
}

type lockWaitReadings struct{ returned atomic.Int32 }

func (r *lockWaitReadings) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, tracedSQLKey{}, data.SQL)
}

func (r *lockWaitReadings) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if sql, _ := ctx.Value(tracedSQLKey{}).(string); sql == lockWaitQuery && data.Err == nil && data.CommandTag.RowsAffected() == 1 {
		r.returned.Add(1)
	}
}

func preOpenedWatchConn(t *testing.T, ctx context.Context, url string, n int, tracer pgx.QueryTracer) func(context.Context) (*pgx.Conn, func(), error) {
	t.Helper()
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.Tracer = tracer
	opened := make(chan *pgx.Conn, n)
	t.Cleanup(func() {
		for {
			select {
			case conn := <-opened:
				conn.Close(context.Background())
			default:
				return
			}
		}
	})
	for range n {
		conn, err := pgx.ConnectConfig(ctx, config.Copy())
		if err != nil {
			t.Fatal(err)
		}
		opened <- conn
	}
	return func(ctx context.Context) (*pgx.Conn, func(), error) {
		select {
		case conn := <-opened:
			return conn, func() {}, nil
		default:
		}
		conn, err := pgx.ConnectConfig(ctx, config.Copy())
		return conn, func() {}, err
	}
}

func TestAUserWriteIsNeverCancelledByTheFirstLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	writerConn := connect(t, ctx, url)
	newWriter := connect(t, ctx, url)
	if _, err := writerConn.Exec(ctx, "create table messages (id integer)"); err != nil {
		t.Fatal(err)
	}
	writer, err := writerConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(ctx, "insert into messages values (1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := newWriter.Exec(ctx, "set lock_timeout = '1s'"); err != nil {
		t.Fatal(err)
	}

	migration := triggerMigration("messages")
	applying := make(chan struct{})
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.Tracer = &watchQueryTracer{onStart: func(sql string) {
		if sql == migration.SQL {
			close(applying)
			<-release
		}
	}}
	runner, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runner.Close(context.Background()) })
	runnerPID, writerPID := runner.PgConn().PID(), writerConn.PgConn().PID()
	locking := Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}
	done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
			return locking.Exec(ctx, tx, migration, nil)
		})
	})
	t.Cleanup(resume)
	select {
	case <-applying:
	case err := <-done:
		t.Fatalf("the migration returned before its first lock was granted: %v", err)
	case <-ctx.Done():
		t.Fatalf("wait for the first lock: %v", ctx.Err())
	}
	var bothGranted bool
	if err := newWriter.QueryRow(ctx, `select
		exists(select 1 from pg_locks where pid = $1 and relation = 'messages'::regclass and mode = 'ShareUpdateExclusiveLock' and granted)
		and exists(select 1 from pg_locks where pid = $2 and relation = 'messages'::regclass and mode = 'RowExclusiveLock' and granted)`,
		runnerPID, writerPID).Scan(&bothGranted); err != nil || !bothGranted {
		t.Fatalf("the first lock and the existing write lock must both be granted: %t, %v", bothGranted, err)
	}
	if _, err := newWriter.Exec(ctx, "insert into messages values (2)"); err != nil {
		t.Fatalf("a new write while the first lock was held failed: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the first write: %v", err)
	}
	resume()
	if err := testwait.Receive(t, "the migration to finish after the writes", done); err != nil {
		t.Fatalf("apply the migration: %v", err)
	}
	var triggerExists bool
	if err := newWriter.QueryRow(ctx, "select exists(select 1 from pg_trigger where tgrelid = 'messages'::regclass and tgname = 'messages_noop_trg')").Scan(&triggerExists); err != nil || !triggerExists {
		t.Errorf("migration trigger exists = %t, want true: %v", triggerExists, err)
	}
	var writtenCount int
	if err := newWriter.QueryRow(ctx, "select count(*) from messages").Scan(&writtenCount); err != nil || writtenCount != 2 {
		t.Errorf("messages has %d rows, want both committed writes: %v", writtenCount, err)
	}
}

func TestTheFirstLockTakesTheTablesADropIndexAndADropTableLockWithoutNamingThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, fixture, sql string
		want               []string
	}{
		{"a plain drop index", "create table things (id integer, kind text); create index things_kind on things (kind)",
			"drop index things_kind;", []string{"things"}},
		{"an alter index set (fastupdate = off) on a GIN index", "create table things (id integer, words tsvector); create index things_words on things using gin (words)",
			"alter index things_words set (fastupdate = off);", []string{"things"}},
		{"a drop table", "create table parents (id integer primary key); create table children (id integer, parent integer references parents)",
			"drop table children;", []string{"children", "parents"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			conn := connect(t, ctx, testpg.URL(t))
			if _, err := conn.Exec(ctx, row.fixture); err != nil {
				t.Fatal(err)
			}
			var want []uint32
			if err := conn.QueryRow(ctx, "select array_agg(c.oid order by c.oid) from pg_class c where c.oid in (select to_regclass(u.name)::oid from unnest($1::text[]) as u(name))", row.want).Scan(&want); err != nil {
				t.Fatal(err)
			}
			migration := Migration{Version: 1, Name: "0001_drop.up.sql", SQL: row.sql}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := (Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}).Exec(ctx, tx, migration, nil); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			var locked []uint32
			if err := tx.QueryRow(ctx, `select coalesce(array_agg(relation order by relation), '{}') from pg_locks
				where pid = pg_backend_pid() and locktype = 'relation' and mode = 'ShareUpdateExclusiveLock'`).Scan(&locked); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(locked, want) {
				t.Errorf("the runner's first lock took SHARE UPDATE EXCLUSIVE on the tables %v, want %v (%v)", locked, want, row.want)
			}
		})
	}
}

func TestTheFirstLockHonorsAlterTableOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	holder := connect(t, ctx, url)
	if _, err := holder.Exec(ctx, `
		create schema rls_first_lock;
		create table rls_first_lock.parent (version integer) partition by range (version);
		create table rls_first_lock.child partition of rls_first_lock.parent for values from (1) to (2)`); err != nil {
		t.Fatal(err)
	}
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx)
	if _, err := held.Exec(ctx, `lock table only rls_first_lock.child in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}

	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeParams["search_path"] = "rls_first_lock,public"
	runner, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close(ctx)
	locking := Locking{Timeout: 250 * time.Millisecond, Clock: clocktest.New(time.Unix(0, 0).UTC())}
	const only = `alter table only rls_first_lock.parent enable row level security;`
	run := func(sql string) error {
		t.Helper()
		tx, err := runner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := locking.Exec(ctx, tx, Migration{Version: 1, Name: "0001_parent.up.sql", SQL: sql}, nil); err != nil {
			return err
		}
		if sql == only {
			var modes []string
			if err := tx.QueryRow(ctx, `select coalesce(array_agg(mode order by mode), '{}')
				from pg_locks
				where pid = pg_backend_pid() and locktype = 'relation' and granted
				  and relation = 'rls_first_lock.parent'::regclass
				  and mode in ('AccessExclusiveLock', 'ShareUpdateExclusiveLock')`).Scan(&modes); err != nil {
				t.Fatal(err)
			}
			if want := []string{"AccessExclusiveLock", "ShareUpdateExclusiveLock"}; !slices.Equal(modes, want) {
				t.Errorf("ONLY migration parent lock modes = %v, want %v", modes, want)
			}
		}
		return nil
	}

	for _, control := range []string{
		`alter table parent enable row level security;`,
		only + ` alter table parent add column note text;`,
		`alter table only parent enable row level security; alter table rls_first_lock.parent add column note text;`,
		`alter table only (rls_first_lock.parent) detach partition rls_first_lock.child;`,
		`do $$ begin if to_regclass('rls_first_lock.child') is not null then execute $q$alter table only rls_first_lock.child enable row level security;$q$; end if; end $$;`,
	} {
		err := run(control)
		var refusal *LockTimeoutError
		if !errors.As(err, &refusal) || !refusal.FirstLock {
			t.Fatalf("control %q: got %v, want a first-lock timeout on the held child", control, err)
		}
	}
	if err := run(only); err != nil {
		t.Errorf("ONLY policy change on parent waited for the held child: %v", err)
	}
	if err := run(`do $$ begin if to_regclass('rls_first_lock.absent') is not null then execute $q$alter table only rls_first_lock.absent enable row level security;$q$; end if; end $$;`); err != nil {
		t.Errorf("guarded EXECUTE on an absent table failed: %v", err)
	}
}

func TestTheFirstLockResolvesQuotedRelations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	setup := connect(t, ctx, url)
	if _, err := setup.Exec(ctx, `
		create schema quoted_first_lock;
		create table quoted_first_lock.parent (id integer);
		create table quoted_first_lock."Foo" (x integer) partition by range (x);
		create table quoted_first_lock."Foo_child" partition of quoted_first_lock."Foo" for values from (1) to (2);
		create table quoted_first_lock.foo (x integer);`); err != nil {
		t.Fatal(err)
	}
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeParams["search_path"] = "quoted_first_lock,public"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, tc := range []struct {
		name, sql     string
		relations     []string
		wantFirstLock []string
	}{
		{
			name:          "quoted_column_before_alter",
			sql:           `CREATE TABLE scratch ("alter table " integer); ALTER TABLE "parent" ADD COLUMN note text;`,
			relations:     []string{"parent"},
			wantFirstLock: []string{"parent"},
		},
		{
			name:          "recursive_touch_of_mixed_case_parent",
			sql:           `ALTER TABLE ONLY "Foo" ENABLE ROW LEVEL SECURITY; CREATE INDEX ON "Foo" (x);`,
			relations:     []string{`"Foo"`, `"Foo_child"`, "foo"},
			wantFirstLock: []string{"Foo", "Foo_child"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			migration := Migration{Version: 1, Name: "0001_quoted.up.sql", SQL: tc.sql}
			if err := (Locking{}).Exec(ctx, tx, migration, nil); err != nil {
				t.Fatal(err)
			}
			var got []string
			if err := tx.QueryRow(ctx, `select coalesce(array_agg(c.relname::text order by names.ord), '{}')
				from unnest($1::text[]) with ordinality as names(name, ord)
				join pg_class c on c.oid = to_regclass(names.name)
				join pg_locks l on l.relation = c.oid
				where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.granted
				  and l.mode = 'ShareUpdateExclusiveLock'`, tc.relations).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.wantFirstLock) {
				t.Errorf("preparatory locks on %v = %v, want %v", tc.relations, got, tc.wantFirstLock)
			}
		})
	}
}

func TestHolderDiagnosisSaysAQueryItMayNotSeeIsNotVisible(t *testing.T) {
	t.Parallel()
	hidden := "<insufficient privilege>"
	shown := "select 'ghp_SECRET' from asks where id = 42"
	for name, tc := range map[string]struct {
		query *string
		want  string
	}{
		"null, as Postgres answers for a session that has ended": {nil, "not visible"},
		"the placeholder, for a session the role may not see":    {&hidden, "not visible"},
		"a query the role may see":                               {&shown, `"select ? from asks where id = ?"`},
	} {
		if got := visibleQuery(tc.query); got != tc.want {
			t.Errorf("%s: visibleQuery() = %q, want %q", name, got, tc.want)
		}
	}
}

func TestADiagnosisRunsAfterRollbackAndHoldsNoLock(t *testing.T) {
	t.Parallel()
	const advisoryKey int64 = 9055001
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	observer := connect(t, ctx, url)
	runnerPID := runner.PgConn().PID()
	if _, err := runner.Exec(ctx, "create table a (id int); create table b (id int)"); err != nil {
		t.Fatal(err)
	}
	holderConn := connect(t, ctx, url)
	holderPID := holderConn.PgConn().PID()
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "select count(*) from b"); err != nil {
		t.Fatal(err)
	}
	migration := Migration{
		Version: 1,
		Name:    "0001_a_then_b.up.sql",
		SQL:     "alter table a add column c int; alter table b add column c int",
	}
	diagnosing := make(chan struct{}, 1)
	observed := make(chan error, 1)
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	tracer := &watchQueryTracer{
		onStart: func(sql string) {
			if strings.HasPrefix(sql, "begin") {
				diagnosing <- struct{}{}
				<-release
			}
		},
		onEnd: func(sql string, err error) {
			if sql == lockWaitQuery {
				select {
				case observed <- err:
				default:
				}
			}
		},
	}
	dial := preOpenedWatchConn(t, ctx, url, 3, tracer)
	var dials atomic.Int32
	fake := clocktest.New(time.Unix(0, 0).UTC())
	run := Locking{
		Clock:       fake,
		RetryBudget: time.Second,
		Deadline:    giveUp(t),
		WatchConn: func(ctx context.Context) (*pgx.Conn, func(), error) {
			dials.Add(1)
			return dial(ctx)
		},
	}.ForRun()
	cut := fake.Now().Add(time.Second)
	done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
			if _, err := runner.Exec(ctx, "select pg_advisory_lock($1)", advisoryKey); err != nil {
				return err
			}
			defer func() {
				_, _ = runner.Exec(context.WithoutCancel(ctx), "select pg_advisory_unlock($1)", advisoryKey)
			}()
			return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
				return run.Exec(ctx, tx, migration, nil)
			})
		})
	})
	t.Cleanup(resume)
	testwait.Until(t, "the runner to hold a and wait on b", func() (bool, bool) {
		select {
		case err := <-done:
			t.Fatalf("the runner returned before it held a and waited on b: %v", err)
		default:
		}
		var holdingAndWaiting bool
		err := observer.QueryRow(ctx, `select
			exists(select 1 from pg_locks where pid = $1 and relation = 'a'::regclass and mode = 'AccessExclusiveLock' and granted)
			and exists(select 1 from pg_locks where pid = $1 and relation = 'b'::regclass and mode = 'AccessExclusiveLock' and not granted and waitstart is not null)`,
			runnerPID).Scan(&holdingAndWaiting)
		if err != nil {
			t.Fatal(err)
		}
		return holdingAndWaiting, holdingAndWaiting
	})
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	firstRead := fake.Now().Add(watchInterval(LockTimeout))
	fake.AwaitArmedAt(t, "the first reading of the blocked statement", firstRead)
	fake.Set(firstRead)
	if err := testwait.Receive(t, "the watch to read the holder before the cut", observed); err != nil {
		t.Fatalf("read the holder before the cut: %v", err)
	}
	fake.Set(cut)
	select {
	case <-diagnosing:
	case err := <-done:
		t.Fatalf("the retry returned before the diagnosis began: %v", err)
	case <-ctx.Done():
		t.Fatalf("wait for the diagnosis: %v", ctx.Err())
	}
	var state string
	var acquired bool
	if err := observer.QueryRow(ctx, "select state, pg_try_advisory_lock($2) from pg_stat_activity where pid = $1", runnerPID, advisoryKey).Scan(&state, &acquired); err != nil {
		t.Fatalf("read the runner state and try the advisory lock during diagnosis: %v", err)
	}
	if state != "idle" || !acquired {
		t.Errorf("during diagnosis runner state = %q and advisory lock available = %t, want idle and true", state, acquired)
	}
	if acquired {
		if _, err := observer.Exec(ctx, "select pg_advisory_unlock($1)", advisoryKey); err != nil {
			t.Fatal(err)
		}
	}
	resume()
	runErr := testwait.Receive(t, "RetryLockTimeouts to return after the diagnosis", done)
	var timedOut *LockTimeoutError
	if !errors.As(runErr, &timedOut) || !timedOut.RunDeadline {
		t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError from the cut", runErr)
	}
	wantDiag := fmt.Sprintf("diagnosis of pid %d", holderPID)
	if len(timedOut.Diagnoses) != 1 || !strings.Contains(timedOut.Diagnoses[0], wantDiag) {
		t.Errorf("timedOut.Diagnoses = %q, want one diagnosis naming %q", timedOut.Diagnoses, wantDiag)
	}
	if !strings.Contains(runErr.Error(), wantDiag) {
		t.Errorf("error %q lacks %q", runErr, wantDiag)
	}
	before := dials.Load()
	DiagnoseLockTimeout(ctx, runErr)
	DiagnoseLockTimeout(ctx, errors.New("not a lock timeout"))
	DiagnoseLockTimeout(ctx, nil)
	if after := dials.Load(); after != before {
		t.Errorf("a second DiagnoseLockTimeout dialed again (%d -> %d)", before, after)
	}
}

func TestARunsBudgetCutCancelsALockWait(t *testing.T) {
	t.Parallel()
	const (
		budget      = 1 * time.Second
		longTimeout = 60 * time.Second
		lateSleep   = 1500 * time.Millisecond
	)
	t.Run("a lock wait running at the deadline", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "select count(*) from t"); err != nil {
			t.Fatal(err)
		}
		migration := Migration{Version: 1, Name: "0001_add_c.up.sql", SQL: "alter table t add column c int"}
		run := Locking{Timeout: longTimeout, RetryBudget: budget, Deadline: giveUp(t)}.ForRun()
		began := time.Now()
		done, _ := retryExec(t, ctx, run, runner, migration)
		err = testwait.Receive(t, "RetryLockTimeouts to return", done)
		elapsed := time.Since(began)
		t.Logf("failed after %s: %v", elapsed.Round(time.Millisecond), err)
		var timedOut *LockTimeoutError
		if !errors.As(err, &timedOut) || !timedOut.RunDeadline {
			t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError with RunDeadline true", err)
		}
		if timedOut.RetryBudget != budget {
			t.Errorf("timedOut.RetryBudget = %v, want %v", timedOut.RetryBudget, budget)
		}
		if elapsed < budget {
			t.Errorf("failed after %s, before the run's budget of %s was spent: the watch cancelled a wait before its attempt's cut",
				elapsed.Round(time.Millisecond), budget)
		}
		requireWaitNamedOrUnread(t, timedOut, "t", "AccessExclusiveLock", holderConn.PgConn().PID(), elapsed-budget)
		for _, want := range []string{"past its retry budget", "next start tries"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lacks %q", err, want)
			}
		}
		var added bool
		if err := runner.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema = current_schema() and table_name = 't' and column_name = 'c')`).Scan(&added); err != nil {
			t.Fatal(err)
		}
		if added {
			t.Error("column c was added, want nothing applied")
		}
		var n int
		if err := holder.QueryRow(ctx, "select count(*) from t").Scan(&n); err != nil {
			t.Errorf("holder's transaction was ended or cancelled: %v", err)
		}
	})

	t.Run("a lock wait that starts after the deadline", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "select count(*) from t"); err != nil {
			t.Fatal(err)
		}
		migration := Migration{
			Version: 1,
			Name:    "0001_sleep_then_add_c.up.sql",
			SQL:     "select pg_sleep(1.5); alter table t add column c int",
		}
		run := Locking{Timeout: longTimeout, RetryBudget: budget, Deadline: giveUp(t)}.ForRun()
		began := time.Now()
		done, _ := retryExec(t, ctx, run, runner, migration)
		err = testwait.Receive(t, "RetryLockTimeouts to return", done)
		elapsed := time.Since(began)
		t.Logf("failed after %s (sleep %s): %v", elapsed.Round(time.Millisecond), lateSleep, err)
		var timedOut *LockTimeoutError
		if !errors.As(err, &timedOut) || !timedOut.RunDeadline {
			t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError with RunDeadline true", err)
		}
		if elapsed < lateSleep {
			t.Errorf("failed after %s, before pg_sleep(%s) finished: the watch interrupted work that was not waiting on a lock",
				elapsed.Round(time.Millisecond), lateSleep)
		}
		requireWaitNamedOrUnread(t, timedOut, "t", "AccessExclusiveLock", holderConn.PgConn().PID(), elapsed-lateSleep)
		var added bool
		if err := runner.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema = current_schema() and table_name = 't' and column_name = 'c')`).Scan(&added); err != nil {
			t.Fatal(err)
		}
		if added {
			t.Error("column c was added, want nothing applied")
		}
		var n int
		if err := holder.QueryRow(ctx, "select count(*) from t").Scan(&n); err != nil {
			t.Errorf("holder's transaction was ended or cancelled: %v", err)
		}
	})

	t.Run("a concurrent index build waiting on a virtualxid past the deadline is not cancelled", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		var one int
		if err := holder.QueryRow(ctx, "select 1").Scan(&one); err != nil {
			t.Fatal(err)
		}
		migration := Migration{
			Version:          1,
			Name:             "0001_t_id_idx.up.sql",
			SQL:              "-- pgmigrate:non-transactional\ncreate index concurrently if not exists t_id_idx on t (id)",
			NonTransactional: true,
		}
		signIn, seenPastDeadline := countCancelReadings(2)
		run := Locking{IndexBuildTimeout: longTimeout, RetryBudget: budget, Deadline: giveUp(t)}.ForRun()
		done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
			return run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
				return run.ExecNonTransactional(ctx, runner, migration, signIn)
			})
		})
		observer := connect(t, ctx, url)
		runnerPID := runner.PgConn().PID()
		testwait.Until(t, "the concurrent build to wait on a virtualxid", func() (bool, bool) {
			select {
			case err := <-done:
				t.Fatalf("ExecNonTransactional ended before waiting on virtualxid: %v", err)
			default:
			}
			var waiting bool
			if err := observer.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'virtualxid')`, runnerPID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting
		})
		testwait.Until(t, "two cancelWaitQuery readings past the cut", func() (struct{}, bool) {
			select {
			case <-seenPastDeadline:
				return struct{}{}, true
			case err := <-done:
				t.Fatalf("ExecNonTransactional ended before post-deadline readings completed: %v", err)
			default:
			}
			return struct{}{}, false
		})
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("commit holder: %v", err)
		}
		if err := testwait.Receive(t, "the concurrent index build to apply once its blocker ended", done); err != nil {
			t.Fatalf("RetryLockTimeouts = %v, want nil (concurrent build past D must not be cancelled)", err)
		}
		var valid bool
		if err := runner.QueryRow(ctx, `select i.indisvalid from pg_index i join pg_class c on c.oid = i.indexrelid where c.relname = 't_id_idx'`).Scan(&valid); err != nil {
			t.Fatalf("look for t_id_idx: %v", err)
		}
		if !valid {
			t.Error("t_id_idx is not valid after the concurrent build completed")
		}
	})

	t.Run("a wait on a row lock while holding access exclusive on a relation the transaction created is not cancelled", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int); insert into t values (1)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "select * from t where id = 1 for update"); err != nil {
			t.Fatal(err)
		}
		migration := Migration{Version: 1, Name: "0001_backfill.up.sql", SQL: "create table n (id int); update t set id = id where id = 1"}
		signIn, seenPastDeadline := countCancelReadings(2)
		run := Locking{Timeout: longTimeout, RetryBudget: budget, Deadline: giveUp(t)}.ForRun()
		done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
			return run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
				return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
					return run.Exec(ctx, tx, migration, signIn)
				})
			})
		})
		observer := connect(t, ctx, url)
		runnerPID := runner.PgConn().PID()
		testwait.Until(t, "the backfill to wait for the holder's row lock while it holds ACCESS EXCLUSIVE on n", func() (bool, bool) {
			select {
			case err := <-done:
				t.Fatalf("the migration ended before it waited for the row lock: %v", err)
			default:
			}
			var waiting, holdsNew bool
			if err := observer.QueryRow(ctx, `select
					exists(select 1 from pg_locks where pid = $1 and not granted and locktype in ('tuple', 'transactionid')),
					exists(select 1 from pg_locks l left join pg_class c on c.oid = l.relation
						where l.pid = $1 and l.granted and l.locktype = 'relation' and l.mode = 'AccessExclusiveLock' and c.oid is null)`, runnerPID).Scan(&waiting, &holdsNew); err != nil {
				t.Fatal(err)
			}
			return waiting && holdsNew, waiting && holdsNew
		})
		testwait.Until(t, "two cancelWaitQuery readings past the cut", func() (struct{}, bool) {
			select {
			case <-seenPastDeadline:
				return struct{}{}, true
			case err := <-done:
				t.Fatalf("the migration ended before the watch's post-deadline readings: %v", err)
			default:
			}
			return struct{}{}, false
		})
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("commit holder: %v", err)
		}
		if err := testwait.Receive(t, "the migration to apply once the holder committed", done); err != nil {
			t.Fatalf("RetryLockTimeouts = %v, want nil (a wait that holds up no reader must not be cancelled at the deadline)", err)
		}
		var created bool
		if err := runner.QueryRow(ctx, `select to_regclass('n') is not null`).Scan(&created); err != nil {
			t.Fatal(err)
		}
		if !created {
			t.Error("table n was not created, want the migration applied")
		}
	})

	t.Run("a wait for share row exclusive while holding access exclusive is cancelled", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, `create table graph_nodes (id int primary key);
create table asks (id int primary key)`); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "insert into graph_nodes values (1)"); err != nil {
			t.Fatal(err)
		}
		migration := Migration{
			Version: 1,
			Name:    "0001_asks_node.up.sql",
			SQL:     "alter table asks add column node_id int, add constraint asks_node foreign key (node_id) references graph_nodes (id) not valid",
		}
		run := Locking{Timeout: longTimeout, RetryBudget: budget, Deadline: giveUp(t)}.ForRun()
		began := time.Now()
		done, _ := retryExec(t, ctx, run, runner, migration)
		err = testwait.Receive(t, "RetryLockTimeouts to return", done)
		elapsed := time.Since(began)
		t.Logf("failed after %s: %v", elapsed.Round(time.Millisecond), err)
		var timedOut *LockTimeoutError
		if !errors.As(err, &timedOut) || !timedOut.RunDeadline {
			t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError with RunDeadline true", err)
		}
		if elapsed < budget {
			t.Errorf("failed after %s, before the run's budget of %s was spent: the watch cancelled a wait before its attempt's cut",
				elapsed.Round(time.Millisecond), budget)
		}
		requireWaitNamedOrUnread(t, timedOut, "graph_nodes", "ShareRowExclusiveLock", holderConn.PgConn().PID(), elapsed-budget)
		var added bool
		if err := runner.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'asks' and column_name = 'node_id')`).Scan(&added); err != nil {
			t.Fatal(err)
		}
		if added {
			t.Error("column node_id was added, want nothing applied")
		}
		var n int
		if err := holder.QueryRow(ctx, "select count(*) from graph_nodes").Scan(&n); err != nil {
			t.Errorf("holder's transaction was ended or cancelled: %v", err)
		}
	})
}

func requireWaitNamedOrUnread(t *testing.T, timedOut *LockTimeoutError, object, mode string, holderPID uint32, sinceEarliestEnd time.Duration) {
	t.Helper()
	if timedOut.Wait == nil {
		if !timedOutReading(timedOut.WatchErr) {
			t.Errorf("timedOut.Wait = <nil> with watch error %v, want the wait on %s, or the timeout that kept the watch from reading it", timedOut.WatchErr, object)
		}
		if len(timedOut.Diagnoses) != 0 {
			t.Errorf("timedOut.Diagnoses = %q with no wait read, want none", timedOut.Diagnoses)
		}
		t.Logf("the watch read no wait before its cancel: %v", timedOut.WatchErr)
		return
	}
	if timedOut.Wait.Object != object || timedOut.Wait.Mode != mode {
		t.Errorf("timedOut.Wait = %+v, want %s on %s", timedOut.Wait, mode, object)
	}
	label := fmt.Sprintf("diagnosis of pid %d", holderPID)
	read := label + ", read when refused: "
	if len(timedOut.Diagnoses) == 1 && timedOutDiagnosis(timedOut.Diagnoses[0], label) {
		if sinceEarliestEnd < LockTimeout {
			t.Errorf("timedOut.Diagnoses = %q within %s of the attempt's earliest end, want one starting %q: a diagnosis times out only after LockTimeout (%s)",
				timedOut.Diagnoses, sinceEarliestEnd.Round(time.Millisecond), read, LockTimeout)
		}
		t.Logf("the holder's diagnosis timed out: %s", timedOut.Diagnoses[0])
		return
	}
	if len(timedOut.Diagnoses) != 1 || !strings.HasPrefix(timedOut.Diagnoses[0], read) {
		t.Errorf("timedOut.Diagnoses = %q, want one diagnosis starting %q", timedOut.Diagnoses, read)
	}
}

func timedOutReading(err error) bool {
	return pgconn.Timeout(err) || errors.Is(err, context.DeadlineExceeded)
}

func timedOutDiagnosis(diagnosis, label string) bool {
	for _, of := range []string{"diagnosis", label} {
		if why, ok := strings.CutPrefix(diagnosis, of+notCollected); ok {
			return strings.HasSuffix(why, context.DeadlineExceeded.Error())
		}
	}
	return false
}

type watchQueryTracer struct {
	onStart func(sql string)
	onEnd   func(sql string, err error)
}

func countCancelReadings(n int32) (signIn func(context.Context, *pgx.ConnConfig) error, reached <-chan struct{}) {
	var reads atomic.Int32
	ch := make(chan struct{})
	var once sync.Once
	tracer := &watchQueryTracer{onEnd: func(sql string, _ error) {
		if strings.Contains(sql, "pg_cancel_backend") && reads.Add(1) >= n {
			once.Do(func() { close(ch) })
		}
	}}
	return func(_ context.Context, cfg *pgx.ConnConfig) error {
		cfg.Tracer = tracer
		return nil
	}, ch
}

type tracedSQLKey struct{}

func (t *watchQueryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if t.onStart != nil {
		t.onStart(data.SQL)
	}
	return context.WithValue(ctx, tracedSQLKey{}, data.SQL)
}

func (t *watchQueryTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(tracedSQLKey{}).(string)
	if t.onEnd != nil {
		t.onEnd(sql, data.Err)
	}
}

type cuttingReadings struct {
	started atomic.Int32
	onStart func(ctx context.Context, n int32)
	onEnd   func(n int32, err error)
}

type cuttingReadingKey struct{}

func (c *cuttingReadings) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "pg_cancel_backend") {
		return ctx
	}
	n := c.started.Add(1)
	if c.onStart != nil {
		c.onStart(ctx, n)
	}
	return context.WithValue(ctx, cuttingReadingKey{}, n)
}

func (c *cuttingReadings) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if n, ok := ctx.Value(cuttingReadingKey{}).(int32); ok && c.onEnd != nil {
		c.onEnd(n, data.Err)
	}
}

func TestACutStillClassifiesALockWhenItsResponseIsLost(t *testing.T) {
	t.Parallel()
	t.Run("cutting Scan fails after sending cancelWaitQuery", func(t *testing.T) {
		t.Parallel()
		const lockTimeout = contextCutLockTimeout
		interval := watchInterval(lockTimeout)
		budget := interval + interval/2
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "select count(*) from t"); err != nil {
			t.Fatal(err)
		}
		forwarder := startForwarder(t, url)
		var dials atomic.Int32
		var scanStalled atomic.Bool
		read := make(chan struct{}, 1)
		var direct pgx.ConnConfig
		signIn := func(_ context.Context, cfg *pgx.ConnConfig) error {
			if dials.Add(1) > 1 {
				cfg.Host, cfg.Port, cfg.TLSConfig, cfg.Fallbacks = direct.Host, direct.Port, direct.TLSConfig, direct.Fallbacks
				cfg.Tracer, cfg.DefaultQueryExecMode = direct.Tracer, direct.DefaultQueryExecMode
				return nil
			}
			direct = *cfg
			forwarder.route(cfg)
			cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
			cfg.Tracer = &watchQueryTracer{
				onStart: func(sql string) {
					if strings.Contains(sql, "pg_cancel_backend") {
						scanStalled.Store(true)
						forwarder.stallResponses()
					}
				},
				onEnd: func(sql string, _ error) {
					if !strings.Contains(sql, "pg_cancel_backend") {
						select {
						case read <- struct{}{}:
						default:
						}
					}
				},
			}
			return nil
		}
		migration := Migration{Version: 1, Name: "0001_add_c.up.sql", SQL: "alter table t add column c int"}
		observer := connect(t, ctx, url)
		runnerPID := runner.PgConn().PID()
		fake := clocktest.New(time.Unix(0, 0).UTC())
		run := Locking{Timeout: lockTimeout, RetryBudget: budget, Clock: fake, Deadline: giveUp(t)}.ForRun()
		run.watchOptions = append(run.watchOptions, withCuttingBound("its stalled reply ends only at the cutting reading's own bound, and RetryLockTimeouts must return with RunDeadline before the test's give-up", func() time.Duration { return deadlineCancelTimeout }))
		done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
			return run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
				return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
					return run.Exec(ctx, tx, migration, signIn)
				})
			})
		})
		testwait.Until(t, "the migration to wait for its lock on t", func() (bool, bool) {
			select {
			case err := <-done:
				t.Fatalf("RetryLockTimeouts returned before the migration waited on t: %v", err)
			default:
			}
			var waiting bool
			if err := observer.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and relation = 't'::regclass and waitstart is not null)`, runnerPID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting
		})
		awaitRetryPause(t, fake, done, "the watch's first tick", fake.Now().Add(interval))
		awaitRetryPause(t, fake, done, "the attempt's cut", fake.Now().Add(budget))
		fake.Advance(interval)
		testwait.Until(t, "the watch's first reading", func() (struct{}, bool) {
			select {
			case <-read:
				return struct{}{}, true
			case err := <-done:
				t.Fatalf("RetryLockTimeouts returned before the watch's first reading ended: %v", err)
			default:
			}
			return struct{}{}, false
		})
		fake.Advance(budget - interval)
		err = testwait.Receive(t, "RetryLockTimeouts to return after the cut", done)
		if !scanStalled.Load() || !forwarder.holding() {
			t.Fatalf("the cutting reading's response was not stalled (stalled=%t, holding=%t); err=%v", scanStalled.Load(), forwarder.holding(), err)
		}
		var timedOut *LockTimeoutError
		if !errors.As(err, &timedOut) || !timedOut.RunDeadline {
			t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError with RunDeadline true", err)
		}
		if timedOut.Wait == nil || timedOut.Wait.Object != "t" || timedOut.Wait.Mode != "AccessExclusiveLock" {
			t.Errorf("timedOut.Wait = %+v, want AccessExclusiveLock on t observed before the failed cutting Scan", timedOut.Wait)
		}
		wantDiag := fmt.Sprintf("diagnosis of pid %d", holderConn.PgConn().PID())
		if len(timedOut.Diagnoses) != 1 || !strings.Contains(timedOut.Diagnoses[0], wantDiag) {
			t.Errorf("timedOut.Diagnoses = %q, want one diagnosis naming %q", timedOut.Diagnoses, wantDiag)
		}
	})
}

type readerWait struct {
	setup, read, statement string
	lockType, mode         string
}

func alterBehindAReadOf(table string) readerWait {
	return readerWait{
		setup:     "create table " + table + " (id int)",
		read:      "select count(*) from " + table,
		statement: "alter table " + table + " add column c int",
		lockType:  "relation",
		mode:      "AccessExclusiveLock",
	}
}

func rowLockBehindAReaderOf(table string) readerWait {
	return readerWait{
		setup:     "create table " + table + " (id int); insert into " + table + " values (1)",
		read:      "select id from " + table + " where id = 1 for update",
		statement: "select id from " + table + " where id = 1 for update",
		lockType:  "transactionid",
		mode:      "ShareLock",
	}
}

func waitBehindAReader(t *testing.T, ctx context.Context, url string, blocked *pgx.Conn, w readerWait) (holder pgx.Tx, ended <-chan error, pid uint32) {
	t.Helper()
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, w.setup); err != nil {
		t.Fatal(err)
	}
	holderConn := connect(t, ctx, url)
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, w.read); err != nil {
		t.Fatal(err)
	}
	ended = goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := blocked.Exec(ctx, w.statement)
		return err
	})
	pid = blocked.PgConn().PID()
	testwait.Until(t, "the statement to wait for "+w.mode+" behind the reader", func() (bool, bool) {
		var waiting bool
		if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = $2 and mode = $3 and waitstart is not null)`, pid, w.lockType, w.mode).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	return holder, ended, pid
}

func handedConnections(t *testing.T, ctx context.Context, configs ...*pgx.ConnConfig) func(context.Context) (*pgx.Conn, func(), error) {
	t.Helper()
	conns := make(chan *pgx.Conn, len(configs))
	for _, config := range configs {
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatalf("open a connection for the watch: %v", err)
		}
		conns <- conn
	}
	t.Cleanup(func() {
		for {
			select {
			case conn := <-conns:
				_ = conn.Close(context.Background())
			default:
				return
			}
		}
	})
	return func(ctx context.Context) (*pgx.Conn, func(), error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		select {
		case conn := <-conns:
			return conn, nil, nil
		default:
			return nil, nil, errors.New("the watch dialed for a connection past the ones the test opened")
		}
	}
}

func leftOfGiveUp(t *testing.T) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return time.Until(end)
	}
	return 1<<63 - 1
}

func giveUp(t testing.TB) clock.Deadline {
	return DeadlineForTest(testwait.GiveUpAt(t))
}

type stopped struct {
	wait      *LockWait
	cancelled bool
	err       error
}

type tracedStop struct {
	decided chan struct{}
	once    sync.Once
	stops   chan stopped
}

func newTracedStop() (*tracedStop, watchOption) {
	s := &tracedStop{decided: make(chan struct{}), stops: make(chan stopped, 1)}
	return s, withStopDecided(func() { s.once.Do(func() { close(s.decided) }) })
}

func (s *tracedStop) begin(ctx context.Context, w *watch, err error) {
	go func() {
		var r stopped
		r.wait, r.cancelled, r.err = w.stop(err)
		s.stops <- r
	}()
	select {
	case <-s.decided:
	case <-ctx.Done():
	}
}

func TestACuttingReadingAfterAFailedOneKeepsItsScanPastTheStop(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	blocked := connect(t, ctx, url)
	_, blockedErr, pid := waitBehindAReader(t, ctx, url, blocked, alterBehindAReadOf("t"))

	forwarder := startForwarder(t, url)
	direct, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	direct.DefaultQueryExecMode = pgx.QueryExecModeExec
	cutsCancel := &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}
	stop, stopDecided := newTracedStop()
	var running atomic.Pointer[watch]
	firstEnded := make(chan error, 1)
	direct.Tracer = &cuttingReadings{
		onStart: func(_ context.Context, n int32) {
			switch n {
			case 1:
				forwarder.stall()
			case 2:
				stop.begin(ctx, running.Load(), cutsCancel)
			}
		},
		onEnd: func(n int32, err error) {
			if n == 1 {
				firstEnded <- err
			}
		},
	}
	throughForwarder := direct.Copy()
	forwarder.route(throughForwarder)
	dial := handedConnections(t, ctx, throughForwarder, direct)
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	cut := start.Add(time.Second)
	var bounds atomic.Int32
	w := startWatch(ctx, fake, 2*time.Second, dial, pid, cut, true, giveUp(t), stopDecided, withCuttingBound("its first cutting reading must fail at its own bound while the forwarder stalls it, and its later readings take the test's give-up", func() time.Duration {
		if bounds.Add(1) == 1 {
			return deadlineCancelTimeout
		}
		return leftOfGiveUp(t)
	}))
	running.Store(w)
	defer w.stop(nil)
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the first cutting reading to fail at its own bound", firstEnded); err == nil {
		t.Fatal("the first cutting reading ended with no error, want its own bound to end it: the forwarder swallowed its query")
	}
	fake.AwaitArmedAt(t, "the second cutting reading's tick", cut.Add(deadlineInterval))
	fake.Advance(deadlineInterval)
	s := testwait.Receive(t, "the stop that the second cutting reading's start began to return", stop.stops)
	if s.wait == nil || s.wait.Object != "t" || s.wait.Mode != "AccessExclusiveLock" {
		t.Fatalf("wait = %+v, want AccessExclusiveLock on t: the stop ended the reading that signalled the backend, so it named no wait", s.wait)
	}
	if !s.cancelled {
		t.Errorf("the watch reports no cancel, want one")
	}
	err = testwait.Receive(t, "the blocked statement to be cancelled by the second cutting reading", blockedErr)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
		t.Errorf("the blocked statement ended with %v, want SQLSTATE %s from the second cutting reading", err, pgerrcode.QueryCanceled)
	}
}

func TestACuttingReadingsDialSlowerThanItsBoundStillCancelsTheWait(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	blocked := connect(t, ctx, url)
	_, blockedErr, pid := waitBehindAReader(t, ctx, url, blocked, alterBehindAReadOf("t"))
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	var handed atomic.Bool
	dialEnded := make(chan error, 1)
	dial := func(ctx context.Context) (*pgx.Conn, func(), error) {
		select {
		case <-ctx.Done():
		case <-time.After(2 * deadlineCancelTimeout):
		}
		if err := ctx.Err(); err != nil {
			select {
			case dialEnded <- err:
			default:
			}
			return nil, nil, err
		}
		conn, err := pgx.ConnectConfig(ctx, config)
		if err == nil {
			handed.Store(true)
		}
		return conn, nil, err
	}
	w := startWatch(ctx, clock.Real(), time.Hour, dial, pid, time.Now(), true, giveUp(t), withCuttingBound("a watch that bounded its dial by the reading's bound would meet production's bound, which this dial outlasts, so the test fails it; the readings after the dial take the test's give-up", func() time.Duration {
		if !handed.Load() {
			return deadlineCancelTimeout
		}
		return leftOfGiveUp(t)
	}))
	defer w.stop(nil)
	var ended error
	testwait.Until(t, "the watch to cancel the statement after its slow dial", func() (string, bool) {
		select {
		case err := <-dialEnded:
			t.Fatalf("a dial of the watch ended with %v before it connected, with the watch still running: a dial slower than the reading's bound never connects, so nothing cancels the wait", err)
		case ended = <-blockedErr:
			return "the statement ended", true
		default:
		}
		return "the statement still waits", false
	})
	var pgErr *pgconn.PgError
	if !errors.As(ended, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
		t.Fatalf("the blocked statement ended with %v, want SQLSTATE %s from the watch", ended, pgerrcode.QueryCanceled)
	}
	wait, cancelled, watchErr := w.stop(ended)
	if !cancelled {
		t.Errorf("the watch reports no cancel (watch error %v), want one", watchErr)
	}
	if wait == nil || wait.Object != "t" || wait.Mode != "AccessExclusiveLock" {
		t.Errorf("wait = %+v, want AccessExclusiveLock on t, the wait the cutting reading read", wait)
	}
}

func TestAStopAfterAnEndTheCutCannotHaveCausedEndsTheCuttingReadingInFlight(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	blocked := connect(t, ctx, url)
	holder, blockedErr, pid := waitBehindAReader(t, ctx, url, blocked, rowLockBehindAReaderOf("t"))

	forwarder := startForwarder(t, url)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	forwarder.route(config)
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	stop, stopDecided := newTracedStop()
	var running atomic.Pointer[watch]
	firstEnded := make(chan error, 1)
	secondEnded := make(chan error, 1)
	config.Tracer = &cuttingReadings{
		onStart: func(_ context.Context, n int32) {
			if n == 2 {
				forwarder.stallResponses()
				stop.begin(ctx, running.Load(), nil)
			}
		},
		onEnd: func(n int32, err error) {
			switch n {
			case 1:
				firstEnded <- err
			case 2:
				secondEnded <- err
			}
		},
	}
	dial := handedConnections(t, ctx, config)
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	cut := start.Add(time.Second)
	var bounds atomic.Int32
	w := startWatch(ctx, fake, 2*time.Second, dial, pid, cut, true, giveUp(t), stopDecided, withCuttingBound("its later cutting readings end at half the test's give-up, so a stop that waits out the second fails this test's check of context.Canceled before the give-up ends the test", func() time.Duration {
		if bounds.Add(1) > 1 {
			return leftOfGiveUp(t) / 2
		}
		return leftOfGiveUp(t)
	}))
	running.Store(w)
	defer w.stop(nil)
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the first cutting reading to end", firstEnded); err != nil {
		t.Fatalf("the first cutting reading ended with %v, want its row, which names the wait", err)
	}
	fake.AwaitArmedAt(t, "the second cutting reading's tick", cut.Add(deadlineInterval))
	fake.Advance(deadlineInterval)
	s := testwait.Receive(t, "the stop that the second cutting reading's start began to return", stop.stops)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if ended := testwait.Receive(t, "the runner's statement to return once the holder ended", blockedErr); ended != nil {
		t.Fatalf("the runner's statement ended with %v, want none: the holder ended, and the cut does not cancel a row lock's wait", ended)
	}
	if err := testwait.Receive(t, "the second cutting reading to end", secondEnded); !errors.Is(err, context.Canceled) {
		t.Errorf("the second cutting reading ended with %v, want context.Canceled: the stop waited out a reading whose answer could change nothing", err)
	}
	if s.err != nil {
		t.Errorf("the stop returned the watch error %v, want none: the stop's own end of a reading is no watch failure", s.err)
	}
	if s.cancelled {
		t.Errorf("the watch reports a cancel, want none: no reading signalled the backend, and the stop's end of the second is none")
	}
	if s.wait == nil || s.wait.LockType != "transactionid" {
		t.Errorf("wait = %+v, want the row lock's transactionid wait the first cutting reading read", s.wait)
	}
}

func TestAStopKeepsACuttingReadingWhereTheWatchHasNamedNoWait(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	blocked := connect(t, ctx, url)
	_, _, pid := waitBehindAReader(t, ctx, url, blocked, alterBehindAReadOf("t"))
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	stop, stopDecided := newTracedStop()
	var running atomic.Pointer[watch]
	lockTimedOut := &pgconn.PgError{Code: pgerrcode.LockNotAvailable, Message: "canceling statement due to lock timeout"}
	config.Tracer = &cuttingReadings{onStart: func(_ context.Context, n int32) {
		if n == 1 {
			stop.begin(ctx, running.Load(), lockTimedOut)
		}
	}}
	dial := handedConnections(t, ctx, config)
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	cut := start.Add(time.Second)
	w := startWatch(ctx, fake, 2*time.Second, dial, pid, cut, true, giveUp(t), stopDecided)
	running.Store(w)
	defer w.stop(nil)
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	s := testwait.Receive(t, "the stop that the cutting reading's start began to return", stop.stops)
	if s.err != nil {
		t.Errorf("the stop returned the watch error %v, want none", s.err)
	}
	if s.wait == nil || s.wait.Object != "t" || s.wait.Mode != "AccessExclusiveLock" {
		t.Fatalf("wait = %+v, want AccessExclusiveLock on t: the stop abandoned the only reading that could name the wait, so the error names no lock and diagnoses no holder", s.wait)
	}
}

func TestALockTimeoutOnASecondLockNamesThatLockAndItsHolder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, "create table a (id int); create table b (id int)"); err != nil {
		t.Fatal(err)
	}
	holding := func(table string) (pgx.Tx, uint32) {
		conn := connect(t, ctx, url)
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, "lock table "+table+" in share update exclusive mode"); err != nil {
			t.Fatal(err)
		}
		return tx, conn.PgConn().PID()
	}
	holderOfA, pidOfA := holding("a")
	_, pidOfB := holding("b")
	runner := connect(t, ctx, url)
	pid := runner.PgConn().PID()
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "set local lock_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := tx.Exec(ctx, "lock table a, b in share update exclusive mode")
		return err
	})
	waitingOn := func(table string) {
		t.Helper()
		testwait.Until(t, "the runner's LOCK TABLE to wait on "+table, func() (bool, bool) {
			var waiting bool
			if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and relation = to_regclass($2) and waitstart is not null)`, pid, table).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting
		})
	}
	waitingOn("a")

	forwarder := startForwarder(t, url)
	direct, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	watched := direct.Copy()
	forwarder.route(watched)
	watched.DefaultQueryExecMode = pgx.QueryExecModeExec
	var secondReading atomic.Pointer[context.Context]
	firstEnded := make(chan error, 1)
	secondEnded := make(chan error, 1)
	watched.Tracer = &cuttingReadings{
		onStart: func(ctx context.Context, n int32) {
			if n == 2 {
				secondReading.Store(&ctx)
			}
		},
		onEnd: func(n int32, err error) {
			switch n {
			case 1:
				firstEnded <- err
			case 2:
				secondEnded <- err
			}
		},
	}
	stopDecided := func() {
		switch reading := secondReading.Load(); {
		case reading == nil:
			t.Errorf("the stop decided before the second cutting reading started, want it to decide while that reading's answer is held")
		case errors.Is((*reading).Err(), context.Canceled):
			t.Errorf("the stop ended the second cutting reading before it decided, want that reading kept: it names b, the lock the statement timed out on")
		}
		forwarder.releaseResponses()
	}
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	run := Locking{Timeout: time.Minute, RetryBudget: time.Second, Clock: fake, Deadline: giveUp(t), WatchConn: handedConnections(t, ctx, watched, direct)}.ForRun()
	cut := start.Add(time.Second)
	lockTimedOut := make(chan struct{})
	done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		bound := LockTimeoutError{Migration: "0001_lock_a_and_b.up.sql", Timeout: run.Timeout}
		return run.watchExec(ctx, runner, bound, nil, false, func(ctx context.Context) error {
			select {
			case <-lockTimedOut:
				return &pgconn.PgError{Code: pgerrcode.LockNotAvailable, Message: "canceling statement due to lock timeout"}
			case <-ctx.Done():
				return ctx.Err()
			}
		}, withStopDecided(stopDecided))
	})
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the first cutting reading to end", firstEnded); err != nil {
		t.Fatalf("the first cutting reading ended with %v, want its row, which names the wait on a", err)
	}
	if err := holderOfA.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitingOn("b")
	held := forwarder.holdResponses()
	fake.AwaitArmedAt(t, "the second cutting reading's tick", cut.Add(deadlineInterval))
	fake.Advance(deadlineInterval)
	testwait.Receive(t, "the forwarder to hold the answer of the second cutting reading", held)
	close(lockTimedOut)
	err = testwait.Receive(t, "watchExec to return the statement's lock timeout", done)
	if ended := testwait.Receive(t, "the second cutting reading to end", secondEnded); ended != nil {
		t.Errorf("the second cutting reading ended with %v, want its row: the stop ended the reading of the lock the statement timed out on", ended)
	}
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("watchExec = %v, want a *LockTimeoutError", err)
	}
	if wait := timedOut.Wait; wait == nil || wait.Object != "b" || !slices.ContainsFunc(wait.Holders, func(s Session) bool { return s.PID == pidOfB }) {
		t.Errorf("the error names the wait %+v, want b's, queued behind pid %d, not a's, behind pid %d: %v", wait, pidOfB, pidOfA, err)
	}
	DiagnoseLockTimeout(ctx, err)
	wantDiag := fmt.Sprintf("diagnosis of pid %d", pidOfB)
	if len(timedOut.Diagnoses) != 1 || !strings.Contains(timedOut.Diagnoses[0], wantDiag) {
		t.Errorf("the diagnoses are %q, want one naming %q, b's holder", timedOut.Diagnoses, wantDiag)
	}
}

func TestACuttingReadingTheStopEndedCannotCancelTheRunnersNextStatement(t *testing.T) {
	t.Parallel()
	t.Run("before its connection answered a reading", func(t *testing.T) {
		t.Parallel()
		stoppedReadingCannotCancelTheNextStatement(t, alterBehindAReadOf("t1"), 1)
	})
	t.Run("after its connection answered a reading", func(t *testing.T) {
		t.Parallel()
		stoppedReadingCannotCancelTheNextStatement(t, rowLockBehindAReaderOf("t1"), 2)
	})
}

func stoppedReadingCannotCancelTheNextStatement(t *testing.T, firstWait readerWait, held int32) {
	t.Helper()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	firstReader, first, pid := waitBehindAReader(t, ctx, url, runner, firstWait)

	forwarder := startForwarder(t, url)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	forwarder.route(config)
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	holding := make(chan (<-chan struct{}), 1)
	answered := make(chan error, 1)
	config.Tracer = &cuttingReadings{
		onStart: func(_ context.Context, n int32) {
			if n == held {
				holding <- forwarder.holdNextRequest()
			}
		},
		onEnd: func(n int32, err error) {
			if n < held {
				answered <- err
			}
		},
	}
	dial := handedConnections(t, ctx, config)
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	cut := start.Add(time.Second)
	w := startWatch(ctx, fake, 2*time.Second, dial, pid, cut, true, giveUp(t))
	defer w.stop(nil)
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	if held > 1 {
		if err := testwait.Receive(t, "the first cutting reading to answer", answered); err != nil {
			t.Fatalf("the first cutting reading ended with %v, want its row, which pins its connection", err)
		}
		fake.AwaitArmedAt(t, "the second cutting reading's tick", cut.Add(deadlineInterval))
		fake.Advance(deadlineInterval)
	}
	testwait.Receive(t, "the forwarder to hold the stopped reading's query", testwait.Receive(t, "the reading to hold to start", holding))
	if err := firstReader.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the runner's first statement to return once its reader ended", first); err != nil {
		t.Fatalf("the runner's first statement ended with %v, want none", err)
	}
	if _, _, watchErr := w.stop(nil); watchErr != nil {
		t.Fatalf("the stop returned the watch error %v, want none", watchErr)
	}
	testwait.Until(t, "Postgres to close the cancel request that the stopped reading's connection sent as it closed", func() (int, bool) {
		ends := forwarder.serverEndsBesideTheHeld()
		return ends, ends > 0
	})
	secondReader, second, _ := waitBehindAReader(t, ctx, url, runner, alterBehindAReadOf("t2"))
	forwarder.releaseRequest()
	row := testwait.Until(t, "the stopped reading's answer once Postgres ran it", func() ([][]byte, bool) {
		return cuttingReadingRow(t, forwarder.heldAnswer())
	})
	const columns, object, signal = 6, 2, 5
	if len(row) != columns || string(row[object]) != "t2" {
		t.Fatalf("the stopped reading answered %q, want the %d columns of the cutting reading's row of the runner's next statement's wait on t2", row, columns)
	}
	switch string(row[signal]) {
	case "t":
		err := testwait.Receive(t, "the runner's next statement to end after the stopped reading signalled its backend", second)
		t.Fatalf("the runner's next statement ended with %v while its reader still held t2, want it still waiting: the reading the stop ended signalled its backend once Postgres ran it", err)
	case "f":
	default:
		t.Fatalf("the stopped reading's signal column is %q, want false", row[signal])
	}
	select {
	case err := <-second:
		t.Fatalf("the runner's next statement ended with %v while its reader still held t2, want it still waiting", err)
	default:
	}
	if err := secondReader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the runner's next statement to return once its reader ended", second); err != nil {
		t.Errorf("the runner's next statement ended with %v, want none", err)
	}
}

func cuttingReadingRow(t *testing.T, answer []byte) (row [][]byte, complete bool) {
	t.Helper()
	frontend := pgproto3.NewFrontend(bytes.NewReader(answer), io.Discard)
	for {
		message, err := frontend.Receive()
		if err != nil {
			return nil, false
		}
		switch m := message.(type) {
		case *pgproto3.DataRow:
			row = make([][]byte, len(m.Values))
			for i, value := range m.Values {
				row[i] = bytes.Clone(value)
			}
		case *pgproto3.ErrorResponse:
			t.Fatalf("the stopped reading ended with SQLSTATE %s: %s, want its row", m.Code, m.Message)
		case *pgproto3.ReadyForQuery:
			return row, true
		}
	}
}

func stringConstants(node *pg_query.Node, found *[]string) {
	var visit func(protoreflect.Message)
	visit = func(m protoreflect.Message) {
		if s, ok := m.Interface().(*pg_query.String); ok {
			*found = append(*found, s.GetSval())
		}
		m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			switch {
			case fd.Kind() != protoreflect.MessageKind:
			case fd.IsList():
				for i := range v.List().Len() {
					visit(v.List().Get(i).Message())
				}
			default:
				visit(v.Message())
			}
			return true
		})
	}
	visit(node.ProtoReflect())
}

func TestALockingPinsItsStatementTimeoutExactlyOrRefusesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	const statementTimeoutSetting = "select current_setting('statement_timeout')"
	for _, row := range []struct {
		timeout time.Duration
		want    string
		refused bool
	}{
		{timeout: 0, want: "5min"},
		{timeout: time.Millisecond, want: "1ms"},
		{timeout: 1500 * time.Millisecond, want: "1500ms"},
		{timeout: 2147483647 * time.Millisecond, want: "2147483647ms"},
		{timeout: 500 * time.Microsecond, want: "7s", refused: true},
		{timeout: 10 * time.Nanosecond, want: "7s", refused: true},
		{timeout: -time.Nanosecond, want: "7s", refused: true},
		{timeout: 1500 * time.Microsecond, want: "7s", refused: true},
		{timeout: 2147483648 * time.Millisecond, want: "7s", refused: true},
	} {
		t.Run("StatementTimeout "+row.timeout.String(), func(t *testing.T) {
			conn := connect(t, ctx, url)
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, "set local statement_timeout = '7s'"); err != nil {
				t.Fatal(err)
			}
			readback := &statementPinReadback{Tx: tx}
			pinErr := Locking{StatementTimeout: row.timeout}.Pin(ctx, readback)
			if pinErr != nil {
				if err := tx.QueryRow(ctx, statementTimeoutSetting).Scan(&readback.statementTimeout); err != nil {
					t.Fatalf("read the statement_timeout after Pin returned %v: %v", pinErr, err)
				}
			}
			refusal := "its StatementTimeout is " + row.timeout.String() + ": Postgres takes statement_timeout"
			if row.refused != (pinErr != nil) || (pinErr != nil && (!errors.Is(pinErr, errUnpinnableTimeout) || !strings.Contains(pinErr.Error(), refusal))) {
				t.Errorf("Pin under a StatementTimeout of %v returned %v, want refused %v, by the refusal %q", row.timeout, pinErr, row.refused, refusal)
			}
			if readback.statementTimeout != row.want {
				t.Errorf("after Pin under a StatementTimeout of %v, statement_timeout is %q, want %q", row.timeout, readback.statementTimeout, row.want)
			}
		})
	}
}

type statementPinReadback struct {
	pgx.Tx
	statementTimeout string
}

func (r *statementPinReadback) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	for i := 0; i < len(args); i += 2 {
		if args[i] != "statement_timeout" {
			continue
		}
		rows, err := r.Tx.Query(ctx, sql, args...)
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		values := make([]string, len(args)/2)
		dest := make([]any, len(values))
		for j := range values {
			dest[j] = &values[j]
		}
		return pgx.ForEachRow(rows, dest, func() error {
			r.statementTimeout = values[i/2]
			return nil
		})
	}
	return r.Tx.Exec(ctx, sql, args...)
}
