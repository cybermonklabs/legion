//go:build testhooks

package store

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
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
