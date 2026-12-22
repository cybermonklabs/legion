package pgmigrate

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

// contextCutLockTimeout is the lock_timeout a row gives its migration where the row's own steps
// must all come before Postgres cancels the migration's wait, and nothing the row judges reads that
// timeout: an observer's read of pg_locks, the move of a fake clock and the lock watch's dial and
// first query. Postgres enforces it on the wall clock, and a starved database took longer than
// production's 5 s for those steps, so the row ran out of its window with nothing wrong. Ten
// minutes outlasts the Bazel target's 300 s give-up and go test's default 10 m, so in practice the
// row ends the wait, not Postgres; a longer -timeout or -timeout 0 would not reach the cancel either
// way, since the row lets the holder go first.
const contextCutLockTimeout = 10 * time.Minute

// contextCutRig is a runner whose migration waits on a lock a holder takes first, and an observer
// that reads, on a connection of its own, what the runner and the lock watch do. Each wait is for a
// fact the observer reads or the lock watch's fake clock shows, through testwait, so a fact that
// never comes fails the test naming it. Each wait also reads done, and fails at once with Exec's
// result when Exec returns first: once Exec has returned, the fact the wait reads never comes, and
// the wait would run on until testwait gives up near the binary's deadline, naming that fact and
// never printing Exec's error.
type contextCutRig struct {
	runner, observer *pgx.Conn
	holder           pgx.Tx
	// done carries Exec's result. A test sets it from goUntilCleanup, so the test's cleanup waits
	// for the goroutine that uses runner before the cleanup that closes runner runs. It is nil
	// until then, and a receive on a nil channel blocks, which each wait's select handles.
	done <-chan error
}

func newContextCutRig(t *testing.T) *contextCutRig {
	t.Helper()
	ctx := context.Background()
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	holderConn := connect(t, ctx, url)
	rig := &contextCutRig{runner: runner, observer: connect(t, ctx, url)}
	if _, err := rig.runner.Exec(ctx, "create table things (kind text)"); err != nil {
		t.Fatal(err)
	}
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table things in access share mode"); err != nil {
		t.Fatal(err)
	}
	rig.holder = holder
	return rig
}

// contextCutReading is one answer of the observer's query: whether the fact holds, and the
// database's clock at that reading.
type contextCutReading struct {
	Holds bool
	At    time.Time
}

// until reads query, which answers one boolean and one time, until the boolean is true, and
// answers the time. Before each reading it fails at once with Exec's result when Exec has returned
// (failIfExecReturned), rather than read again for a fact that cannot come.
func (r *contextCutRig) until(t *testing.T, what, query string, args ...any) time.Time {
	t.Helper()
	return testwait.Until(t, what, func() (contextCutReading, bool) {
		r.failIfExecReturned(t, what)
		var reading contextCutReading
		if err := r.observer.QueryRow(context.Background(), query, args...).Scan(&reading.Holds, &reading.At); err != nil {
			t.Fatalf("read whether %s: %v", what, err)
		}
		return reading, reading.Holds
	}).At
}

// failIfExecReturned fails the test at once, naming what it waits for and Exec's result, when
// Exec has returned. Call it only before the test cancels Exec's context: after the cancel, a
// result on done is the one the test waits for, and this check would fail a passing test. Before
// the cancel, a result on done means Exec returned before the fact came (Postgres cancelled the
// runner's ALTER at the Locking's lock_timeout, say), and no later reading would show the fact.
func (r *contextCutRig) failIfExecReturned(t *testing.T, what string) {
	t.Helper()
	select {
	case err := <-r.done:
		t.Fatalf("Exec returned before %s: %v", what, err)
	default:
	}
}

// runnerWaits waits until the runner's backend waits on a lock it was not granted, and answers the
// database's clock at that reading.
func (r *contextCutRig) runnerWaits(t *testing.T) time.Time {
	t.Helper()
	return r.until(t, "the runner waits on the holder's lock",
		`select exists(select 1 from pg_locks where pid = $1 and not granted), clock_timestamp()`,
		r.runner.PgConn().PID())
}

// watchReadSince waits until the lock watch has finished a reading it started at or after since:
// a backend of this database, other than the observer, idle after the watch's query
// (lockWaitQuery, which alone calls pg_blocking_pids on w.pid).
func (r *contextCutRig) watchReadSince(t *testing.T, since time.Time) {
	t.Helper()
	r.until(t, "the lock watch reads the runner again",
		`select exists(select 1 from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and state = 'idle'
				and query like '%pg_blocking_pids(w.pid)%' and query_start >= $1), clock_timestamp()`,
		since)
}

// watchReads has the lock watch, whose Locking runs on fake, take its next reading, and waits
// until it has finished that reading, started at or after since. The watch reads only at a tick
// the test moves the fake to, and its ticks are interval apart from the fake's moment, which only
// this moves: it moves the fake to the next once the watch has armed it, which the watch does only
// once the reading before it is done (clock.Ticker). The wait for that tick reads done as until's
// waits do, since a watch whose Exec has returned stops its ticker and arms no tick again.
func (r *contextCutRig) watchReads(t *testing.T, fake *clocktest.Fake, interval time.Duration, since time.Time) {
	t.Helper()
	next := fake.Now().Add(interval)
	what := "the lock watch arms its next tick, due at " + next.Format(time.RFC3339Nano)
	testwait.Until(t, what, func() ([]time.Time, bool) {
		r.failIfExecReturned(t, what)
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, next.Equal)
	})
	fake.Advance(interval)
	r.watchReadSince(t, since)
}

// A context that ends a migration after its lock wait ended, while the migration runs a statement
// that waits on no lock, cut no lock wait: Exec returns the context's error as it returns any
// other error, and no *LockTimeoutError. One would name the lock the migration already holds and
// a holder that has left, and tell whoever reads the boot's log to end that holder. The lock
// watch keeps the wait it read after the migration got past it (watch.observe), so the wait it
// answers says nothing of whether the migration still waited when the context ended.
//
// The runner applies the migration through a Locking on a fake clock, so the watch reads only where
// the test moves the fake to its tick: once while the runner waits on the holder's lock, which the
// watch records, and once after the runner holds it and sleeps, which reads no wait and keeps that
// record. Its Timeout is contextCutLockTimeout, not production's 5 s: Postgres enforces it on the
// wall clock, and the observer's read of pg_locks, the move of the fake and the watch's dial and
// query must all come inside it, which a starved database can take longer than 5 s to do
// (Postgres then cancelled the runner and Exec returned before the watch read). No verdict reads
// the Timeout's length.
func TestACancelAfterTheLockWaitEndedIsNoLockTimeout(t *testing.T) {
	t.Parallel()
	rig := newContextCutRig(t)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	locking := Locking{Timeout: contextCutLockTimeout, Clock: fake}
	cut, cancel := context.WithCancel(context.Background())
	defer cancel()
	rig.done = goUntilCleanup(t, cut, func(cut context.Context) error {
		return pgx.BeginFunc(cut, rig.runner, func(tx pgx.Tx) error {
			return locking.Exec(cut, tx, Migration{
				Name: "0001_added.up.sql",
				SQL:  "alter table things add column added int; select pg_sleep(60)",
			}, nil)
		})
	})
	rig.watchReads(t, fake, watchInterval(locking.timeout()), rig.runnerWaits(t))
	if err := rig.holder.Rollback(context.Background()); err != nil {
		t.Fatalf("end the holder: %v", err)
	}
	sleeping := rig.until(t, "the runner holds the lock and sleeps",
		`select coalesce(bool_or(wait_event = 'PgSleep'), false), clock_timestamp() from pg_stat_activity where pid = $1`,
		rig.runner.PgConn().PID())
	rig.watchReads(t, fake, watchInterval(locking.timeout()), sleeping)
	cancel()
	err := testwait.Receive(t, "Exec to return once its context is cancelled", rig.done)
	var named *LockTimeoutError
	if errors.As(err, &named) {
		t.Errorf("err = %v\nwant no *LockTimeoutError: the migration held its lock and waited on none when the context ended, yet the error names the wait on %+v", err, named.Wait)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want errors.Is(context.Canceled) to hold", err)
	}
}
