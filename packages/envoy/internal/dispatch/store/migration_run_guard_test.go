//go:build testhooks

package store

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAMigrationRunRetakesItsSharedKeyAfterItsSessionEnds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := openStepTestStore(t)
	files := fstest.MapFS{"migrations/0001_t.up.sql": {Data: []byte("create table t (k integer)")}}
	if err := database.MigrateSet(ctx, files); err != nil {
		t.Fatal(err)
	}
	files["migrations/0002_k.up.sql"] = &fstest.MapFile{Data: markedBuildText("t_k", "t (k)")}
	migrations, err := pgmigrate.LoadBuilt(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	guarded, finish := database.guardMigrationRun(ctx)
	defer func() { finish() }()
	guard := guarded.Value(migrationRunGuardKey{}).(*migrationRunGuard)
	guard.mu.Lock()
	var pid uint32
	var idle string
	var idleErr error
	if guard.conn != nil {
		pid = guard.conn.PgConn().PID()
		idleErr = guard.conn.QueryRow(ctx, "show idle_session_timeout").Scan(&idle)
	}
	guard.mu.Unlock()
	if pid == 0 {
		t.Fatal("the migration run has no key session")
	}
	if idleErr != nil || idle != "1min" {
		t.Fatalf("idle timeout = %q (%v), want 1min", idle, idleErr)
	}
	if _, err := database.Pool.Exec(ctx, "select pg_terminate_backend($1)", pid); err != nil {
		t.Fatal(err)
	}
	if ran, err := database.applyNonTransactionalMigration(guarded, database.migrationRun(), migrations, migrations[1], nil); err != nil || !ran {
		t.Fatalf("the nontransactional attempt ran %t (%v); want its index built and version recorded", ran, err)
	}
	guard.mu.Lock()
	var replacement uint32
	if guard.conn != nil {
		replacement = guard.conn.PgConn().PID()
	}
	guard.mu.Unlock()
	if replacement == 0 || replacement == pid {
		t.Fatal("the next try did not replace the ended run-key session")
	}
	var held bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks l where l.pid = $1 and `+pgmigrate.AdvisoryKeyHeld("l", "$2")+` and l.mode = 'ShareLock')`, replacement, MigrationRunLockKey).Scan(&held); err != nil || !held {
		t.Fatalf("replacement key held = %t (%v)", held, err)
	}
	finish()
	finish = func() {}
	if !keyFree(t, connectForTest(t, context.Background(), database), MigrationRunLockKey) {
		t.Fatal("the completed migration run still holds its key")
	}
}

// TestAMigrationRunRenewsItsSharedKey: the session of a run's key ends after 60 idle seconds, and a
// run can stay in one statement for longer. So every 20 seconds, with no new try of the run, that
// session answers a statement and keeps its key, and a session that has ended is replaced.
func TestAMigrationRunRenewsItsSharedKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	fake := clocktest.New(time.Now())
	_, finish := database.guardMigrationRunOn(ctx, fake)
	defer finish()
	fake.AwaitArmed(t, "the run's wait before its first renewal", 1)
	holder := func(when string) (pid int32, answered time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select a.pid, a.state_change from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.database = (select oid from pg_database where datname = current_database())
			and `+pgmigrate.AdvisoryKeyHeld("l", "$1")+` and l.mode = 'ShareLock'`, MigrationRunLockKey).Scan(&pid, &answered); err != nil {
			t.Fatalf("read the session that holds the run's key %s: %v", when, err)
		}
		return pid, answered
	}
	renew := func(which string) {
		t.Helper()
		fake.Advance(20 * time.Second)
		fake.AwaitArmed(t, "the run's wait after its "+which+" renewal", 1)
	}
	first, before := holder("at the start")
	renew("first")
	if pid, after := holder("after a renewal"); pid != first || !after.After(before) {
		t.Errorf("20 seconds on, session %d holds the run's key and last answered at %s; want session %d, and an answer after %s", pid, after, first, before)
	}
	if _, err := database.Pool.Exec(ctx, "select pg_terminate_backend($1)", first); err != nil {
		t.Fatal(err)
	}
	waitForGoneBackend(t, database, first, "the run's key has its old session")
	renew("second")
	if pid, _ := holder("after its session ended"); pid == first {
		t.Errorf("session %d still holds the run's key after its end", pid)
	}
}
