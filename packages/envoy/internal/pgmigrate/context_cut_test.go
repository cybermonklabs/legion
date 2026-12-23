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

const contextCutLockTimeout = 10 * time.Minute

type contextCutRig struct {
	runner, observer *pgx.Conn
	holder           pgx.Tx
	done             <-chan error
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

type contextCutReading struct {
	Holds bool
	At    time.Time
}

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

func (r *contextCutRig) failIfExecReturned(t *testing.T, what string) {
	t.Helper()
	select {
	case err := <-r.done:
		t.Fatalf("Exec returned before %s: %v", what, err)
	default:
	}
}

func (r *contextCutRig) runnerWaits(t *testing.T) time.Time {
	t.Helper()
	return r.until(t, "the runner waits on the holder's lock",
		`select exists(select 1 from pg_locks where pid = $1 and not granted), clock_timestamp()`,
		r.runner.PgConn().PID())
}

func (r *contextCutRig) watchReadSince(t *testing.T, since time.Time) {
	t.Helper()
	r.until(t, "the lock watch reads the runner again",
		`select exists(select 1 from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and state = 'idle'
				and query like '%pg_blocking_pids(w.pid)%' and query_start >= $1), clock_timestamp()`,
		since)
}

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
