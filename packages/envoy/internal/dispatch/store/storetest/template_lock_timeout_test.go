package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATemplateBuildWaitsOutALockHolderPastTheRunnersAttempts holds the build of Open's template to
// INFRA-3149's answer on its lock_timeout (templateLockTimeout): a session that holds a lock a
// migration of the template needs for longer than production's attempts and pauses, and less than
// the give-up, is waited out in one wait, and the build passes; at production's value the runner
// gives up after three waits. A holder that never lets go fails the build at the give-up, with an
// error that names it. The test cannot wait for its own binary's give-up, so that case gives the
// clock and the lock_timeout one give-up a few seconds ahead, as the build gives both the binary's.
func TestATemplateBuildWaitsOutALockHolderPastTheRunnersAttempts(t *testing.T) {
	t.Parallel()
	t.Run("one wait outlasts production attempts", func(t *testing.T) {
		t.Parallel()
		const hold = 21 * time.Second
		attempts := pgmigrate.LockTimeoutAttempts*pgmigrate.LockTimeout + (pgmigrate.LockTimeoutAttempts-1)*pgmigrate.LockTimeoutRetryPause
		if hold <= attempts {
			t.Fatalf("the holder releases after %s of waiting, which does not outlast production's %s of attempts and pauses", hold, attempts)
		}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		database, holder, _ := holdAsksForTemplateBuild(t, ctx)
		end, bounded := testwait.GiveUpAt(t)
		c := templateClock(end, bounded)
		lockTimeout := templateLockTimeout(end, bounded)
		result := make(chan error, 1)
		go func() { result <- migrateTemplate(ctx, database, c, lockTimeout) }()

		type lockWait struct {
			pid     uint32
			started time.Time
			elapsed time.Duration
		}
		var first lockWait
		last := testwait.Until(t, fmt.Sprintf("one template migration lock wait on asks to exceed %s", hold), func() (lockWait, bool) {
			// Keep the holder in place if a wait ends early. The runner can exhaust its retries
			// and report the cause, but no retry can count toward the original wait's age.
			select {
			case err := <-result:
				t.Fatalf("template build returned before one wait on asks exceeded %s: %v", hold, err)
			default:
			}
			var wait lockWait
			err := database.Pool.QueryRow(ctx, `
				select pid, waitstart, clock_timestamp() - waitstart from pg_locks
				where database = (select oid from pg_database where datname = current_database())
				  and relation = 'asks'::regclass and mode = 'AccessExclusiveLock'
				  and not granted and waitstart is not null`).Scan(&wait.pid, &wait.started, &wait.elapsed)
			if errors.Is(err, pgx.ErrNoRows) {
				return wait, false
			}
			if err != nil {
				t.Fatalf("read the template migration's lock wait on asks: %v", err)
			}
			if first.started.IsZero() {
				first = wait
			}
			return wait, wait.elapsed > hold
		})
		if last.pid != first.pid || !last.started.Equal(first.started) {
			t.Fatalf("the wait on asks changed from pid %d at %v to pid %d at %v before it reached %s", first.pid, first.started, last.pid, last.started, hold)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("release the lock on asks: %v", err)
		}
		if err := testwait.Receive(t, "the template build to finish after releasing asks", result); err != nil {
			t.Fatalf("template build after one wait of %s on asks: %v", last.elapsed, err)
		}
	})
	t.Run("a holder that never lets go fails the build at the give-up", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database, _, pid := holdAsksForTemplateBuild(t, ctx)
		giveUp := time.Now().Add(pgmigrate.LockTimeout + pgmigrate.LockTimeoutRetryPause)
		c, lockTimeout := templateClock(giveUp, true), templateLockTimeout(giveUp, true)
		err := migrateTemplate(ctx, database, c, lockTimeout)
		if returned := time.Now(); returned.Before(giveUp) || !returned.Before(giveUp.Add(pgmigrate.LockTimeoutRetryPause)) {
			t.Errorf("template build returned %v after the give-up; want once its one wait ended there, before a retry's %v pause", returned.Sub(giveUp), pgmigrate.LockTimeoutRetryPause)
		}
		var timeout *pgmigrate.LockTimeoutError
		if !errors.As(err, &timeout) {
			t.Fatalf("template build with asks still locked returned %v; want a LockTimeoutError", err)
		}
		if timeout.Timeout != lockTimeout {
			t.Errorf("reported lock timeout = %s; want %s", timeout.Timeout, lockTimeout)
		}
		if timeout.Wait == nil || timeout.Wait.Mode != "AccessExclusiveLock" || timeout.Wait.Object != "asks" ||
			!slices.ContainsFunc(timeout.Wait.Holders, func(holder pgmigrate.Session) bool { return holder.PID == pid }) {
			t.Errorf("template build error does not report the AccessExclusiveLock wait on asks behind pid %d: %v", pid, err)
		}
	})
}

// holdAsksForTemplateBuild answers a store on an empty database (Empty) migrated through version 1,
// a session that holds asks in access share mode in an open transaction, and that session's backend
// pid: version 2 of a template build on the store then waits for that session.
func holdAsksForTemplateBuild(t *testing.T, ctx context.Context) (*store.Store, pgx.Tx, uint32) {
	t.Helper()
	database, err := store.Open(ctx, Empty(t))
	if err != nil {
		t.Fatalf("open a store on the empty database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	// Version 1 creates asks. Version 2 drops its custom column, which requires an
	// AccessExclusiveLock that conflicts with the holder's ACCESS SHARE lock.
	if err := database.MigrateThrough(ctx, 1); err != nil {
		t.Fatalf("migrate through version 1 for the lock on asks: %v", err)
	}
	var exists bool
	if err := database.Pool.QueryRow(ctx, "select to_regclass('asks') is not null").Scan(&exists); err != nil {
		t.Fatalf("check for asks after migration through version 1: %v", err)
	}
	if !exists {
		t.Fatal("asks does not exist after migration through version 1")
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the lock holder for asks: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	holder, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table asks in access share mode"); err != nil {
		t.Fatalf("lock asks in access share mode: %v", err)
	}
	return database, holder, conn.PgConn().PID()
}
