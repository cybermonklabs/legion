package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATemplateBuildWaitsOutALockHolderPastTheRunnersAttempts checks the build's lock_timeout
// (templateBounds, testdb.LockTimeoutUntil): a lock held past production's lock_timeout, but less
// than the give-up, is waited out in one wait, and the build passes; at production's value the
// runner ends each wait after 5 s and waits again, within its retry budget. A holder that never
// lets go fails the build at the give-up, with an error that names it: the build's
// statement_timeout, testwait.CleanupShare later, ends no such wait first. The test cannot wait for
// its own binary's give-up, so that case gives the clock, the lock_timeout, the statement_timeout
// and the retry budget one give-up a few seconds ahead, as the build gives them the binary's.
func TestATemplateBuildWaitsOutALockHolderPastTheRunnersAttempts(t *testing.T) {
	t.Parallel()
	t.Run("one wait outlasts production attempts", func(t *testing.T) {
		t.Parallel()
		const hold = 23 * time.Second
		if hold <= pgmigrate.LockTimeout {
			t.Fatalf("the holder releases after %s of waiting, which does not outlast production's lock_timeout of %s", hold, pgmigrate.LockTimeout)
		}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		database, holder, _ := holdAsksForTemplateBuild(t, ctx)
		end, bounded := testwait.GiveUpAt(t)
		c := templateClock(end, bounded)
		lockTimeout, statementTimeout := templateBounds(end, bounded)
		result := make(chan error, 1)
		go func() { result <- migrateTemplate(ctx, database, c, lockTimeout, statementTimeout) }()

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
		c := templateClock(giveUp, true)
		lockTimeout, statementTimeout := templateBounds(giveUp, true)
		err := migrateTemplate(ctx, database, c, lockTimeout, statementTimeout)
		// Postgres's lock_timeout, or the run's cut at the same moment (store.Store.MigrateOn), holds
		// the build until the give-up; the runner's own error says that no retry ran after it.
		if returned := time.Now(); returned.Before(giveUp) {
			t.Errorf("template build returned %v before the give-up; want once its one wait ended there", giveUp.Sub(returned))
		}
		if err == nil || !strings.Contains(err.Error(), "after 1 attempt:") {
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

// TestATemplateBuildEndsAStatementCleanupShareAfterTheGiveUp checks the build's statement_timeout
// (templateBounds, pgmigrate.Locking.StatementTimeout): a statement of a transactional migration
// that waits on no lock ends testwait.CleanupShare after the build's give-up, with Postgres's
// statement-timeout error naming the migration, and not at pgmigrate.MigrationStatementTimeout's
// 5 minutes. Where the give-up is further off than those 5 minutes, a migration runs under a
// statement_timeout past both them and its lock_timeout. Each row applies a set of its own under
// the clock and the bounds a build takes (store.Store.MigrateSetOn). The test can wait neither 5
// minutes nor CleanupShare, so the first row's give-up came CleanupShare less a second before the
// build, and the second row reads the bounds its migration ran under.
func TestATemplateBuildEndsAStatementCleanupShareAfterTheGiveUp(t *testing.T) {
	t.Parallel()
	t.Run("a statement that waits on no lock ends CleanupShare after the give-up", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database := openEmpty(t)
		giveUp := time.Now().Add(time.Second - testwait.CleanupShare)
		lockTimeout, statementTimeout := templateBounds(giveUp, true)
		set := fstest.MapFS{"migrations/0001_sleep.up.sql": {Data: []byte("select pg_sleep(30)")}}
		started := time.Now()
		err := database.MigrateSetOn(ctx, set, templateClock(giveUp, true), lockTimeout, statementTimeout)
		returned := time.Now()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "57014" || !strings.Contains(err.Error(), "0001_sleep.up.sql") {
			t.Fatalf("a build whose migration sleeps 30 s returned %v after %v; want Postgres's statement timeout (SQLSTATE 57014) naming 0001_sleep.up.sql", err, returned.Sub(started))
		}
		if at := giveUp.Add(testwait.CleanupShare); returned.Before(at) {
			t.Errorf("the build's statement ended %v before CleanupShare past the give-up; want it to end there", at.Sub(returned))
		}
	})
	t.Run("a give-up past five minutes leaves each statement a bound past it", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database := openEmpty(t)
		giveUp := time.Now().Add(2 * pgmigrate.MigrationStatementTimeout)
		lockTimeout, statementTimeout := templateBounds(giveUp, true)
		set := fstest.MapFS{"migrations/0001_seen.up.sql": {Data: []byte(`create table seen as select
			(select setting::bigint from pg_settings where name = 'lock_timeout') as lock_ms,
			(select setting::bigint from pg_settings where name = 'statement_timeout') as statement_ms`)}}
		if err := database.MigrateSetOn(ctx, set, templateClock(giveUp, true), lockTimeout, statementTimeout); err != nil {
			t.Fatalf("apply 0001_seen under the build's bounds: %v", err)
		}
		var lockMillis, statementMillis int64
		if err := database.Pool.QueryRow(ctx, "select lock_ms, statement_ms from seen").Scan(&lockMillis, &statementMillis); err != nil {
			t.Fatalf("read the bounds 0001_seen ran under: %v", err)
		}
		if lockMillis != lockTimeout.Milliseconds() || statementMillis != statementTimeout.Milliseconds() {
			t.Errorf("0001_seen ran under lock_timeout %d ms and statement_timeout %d ms; want the build's %d ms and %d ms", lockMillis, statementMillis, lockTimeout.Milliseconds(), statementTimeout.Milliseconds())
		}
		if statementMillis <= pgmigrate.MigrationStatementTimeout.Milliseconds() || statementMillis <= lockMillis {
			t.Errorf("0001_seen ran under statement_timeout %d ms; want more than MigrationStatementTimeout's %d ms and than its lock_timeout's %d ms", statementMillis, pgmigrate.MigrationStatementTimeout.Milliseconds(), lockMillis)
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
// closed after t ends.
func openEmpty(t testing.TB) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), Empty(t))
	if err != nil {
		t.Fatalf("open a store on the empty database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	return database
}
