package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATemplateBuildWaitsOutALockHolderPastTheRunnersAttempts checks the build's lock_timeout
// (testdb.LockTimeoutUntil): a lock held longer than production's attempts and pauses, but less
// than the give-up, is waited out in one wait, and the build passes; at production's value the runner
// gives up after three waits. A holder that never lets go fails the build at the give-up, with an
// error that names it. The test cannot wait for its own binary's give-up, so that case gives the
// clock and the lock_timeout one give-up a few seconds ahead, as the build gives both the binary's.
func TestATemplateBuildWaitsOutALockHolderPastTheRunnersAttempts(t *testing.T) {
	t.Parallel()
	t.Run("one wait outlasts production attempts", func(t *testing.T) {
		t.Parallel()
		const hold = 21 * time.Second
		production := pgmigrate.LockTimeoutAttempts*pgmigrate.LockTimeout + (pgmigrate.LockTimeoutAttempts-1)*pgmigrate.LockTimeoutRetryPause
		if hold <= production {
			t.Fatalf("the holder releases after %s of waiting, which does not outlast production's %s of attempts and pauses", hold, production)
		}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		database, holder, _ := holdAsksForTemplateBuild(t, ctx)
		end, bounded := testwait.GiveUpAt(t)
		c := templateClock(end, bounded)
		lockTimeout := testdb.LockTimeoutUntil(end, bounded)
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
		c, lockTimeout := templateClock(giveUp, true), testdb.LockTimeoutUntil(giveUp, true)
		err := migrateTemplate(ctx, database, c, lockTimeout)
		// Postgres's lock_timeout holds the build until the give-up; the runner's own error says
		// that no retry ran after it.
		if returned := time.Now(); returned.Before(giveUp) {
			t.Errorf("template build returned %v before the give-up; want once its one wait ended there", giveUp.Sub(returned))
		}
		if err == nil || !strings.Contains(err.Error(), "after 1 attempts:") {
			t.Errorf("template build with asks still locked returned %v; want its error after one attempt", err)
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
		// The diagnosis runs past the give-up, on the duration the runner asks (templateClock).
		named := fmt.Sprintf("diagnosis of pid %d", pid)
		if !slices.ContainsFunc(timeout.Diagnoses, func(d string) bool { return strings.HasPrefix(d, named) && !strings.Contains(d, "not collected") }) {
			t.Errorf("template build error holds no diagnosis of pid %d: %q", pid, timeout.Diagnoses)
		}
	})
}

// holdAsksForTemplateBuild answers a store on an empty database (Empty) migrated through version 1,
// a session that holds asks in access share mode in an open transaction, and that session's backend
// pid: version 2 of a template build on the store then waits for that session.
func holdAsksForTemplateBuild(t *testing.T, ctx context.Context) (*store.Store, pgx.Tx, uint32) {
	t.Helper()
	database := openEmpty(t)
	// Version 1 creates asks. Version 2 drops its custom column, which requires an
	// AccessExclusiveLock that conflicts with the holder's ACCESS SHARE lock.
	if err := database.MigrateThrough(ctx, 1); err != nil {
		t.Fatalf("migrate through version 1 for the lock on asks: %v", err)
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
	if _, err := holder.Exec(ctx, "lock table asks in access share mode"); err != nil {
		t.Fatalf("lock asks in access share mode: %v", err)
	}
	return database, holder, conn.PgConn().PID()
}

// openEmpty returns a store on a database of its own that carries no migration (Empty), its pool
// closed after t ends: for a rig row whose statements read no table of the migrated schema - select
// pg_current_xact_id(), select 1, tables of the row's own - so the row pays for no migration of a
// schema it never reads.
func openEmpty(t testing.TB) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), Empty(t))
	if err != nil {
		t.Fatalf("open a store on the empty database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	return database
}
