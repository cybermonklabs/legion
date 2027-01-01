//go:build testhooks

package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func withStopDecided(decided func()) watchOption {
	return func(w *watch) { w.stopDecided = decided }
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
