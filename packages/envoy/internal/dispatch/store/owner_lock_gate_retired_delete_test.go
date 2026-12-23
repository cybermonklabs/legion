package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Deregister's DELETE takes server_processes ROW EXCLUSIVE before the real
// server_processes_last_live trigger updates dashboard_builds. Hold the deleted row FOR UPDATE
// to pause between those two relation locks. The migration must queue on server_processes
// without first locking dashboard_builds against the trigger's UPDATE.
func TestTheGateRetirementAndAProcessDeletionBothFinish(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	underLocking(database, 30*time.Second)
	var before time.Time
	if err := database.Pool.QueryRow(ctx, `
		insert into dashboard_builds (build, entry, owner_lock_protocol, last_live_at)
		values ('deleted-build', '/assets/index-deleted.js', $1, now() - interval '2 hours')
		returning last_live_at`, OwnerLockProtocol).Scan(&before); err != nil {
		t.Fatalf("seed the deleted process's dashboard build: %v", err)
	}
	var instance string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, dashboard_build, owner_lock_protocol)
		values (gen_random_uuid(), 'deleted-build', 'deleted-build', $1)
		returning instance::text`, OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("seed the process to deregister: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	var held string
	if err := holder.QueryRow(ctx, `select instance::text from server_processes where instance = $1 for update`, instance).Scan(&held); err != nil {
		t.Fatalf("hold the process row before its deletion: %v", err)
	}
	deleter, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The test rolls the deleter back until it hands the transaction to the deregistration's
	// goroutine, which alone uses it and rolls it back from then on.
	deleterHandedOff := false
	defer func() {
		if !deleterHandedOff {
			_ = deleter.Rollback(context.Background())
		}
	}()
	if _, err := deleter.Exec(ctx, `
		set local deadlock_timeout = '100ms';
		set local lock_timeout = '20s';
		set local statement_timeout = '20s'`); err != nil {
		t.Fatalf("bound the staged deregistration: %v", err)
	}
	deletePID := int32(InnerConnForTest(deleter).PgConn().PID())
	holderPID := int32(InnerConnForTest(holder).PgConn().PID())
	deleted := make(chan error, 1)
	deleterCtx, cancelDeleter := context.WithCancel(ctx)
	deleteFinished := make(chan struct{})
	deleterHandedOff = true
	go func() {
		defer close(deleteFinished)
		// This is processes.Registration.Deregister's statement; its existing AFTER DELETE
		// statement trigger, not a test replacement, stamps the dashboard build.
		tag, err := deleter.Exec(deleterCtx, `delete from server_processes where instance = $1`, instance)
		if err == nil {
			if tag.RowsAffected() != 1 {
				t.Errorf("deregistration deleted %d rows, want 1", tag.RowsAffected())
			}
			err = deleter.Commit(deleterCtx)
		}
		_ = deleter.Rollback(context.Background())
		deleted <- err
	}()
	// A failure below cancels the deregistration and waits for its goroutine, which rolls the
	// deleter back, so the test's goroutine never touches the transaction while the DELETE is in
	// its query.
	defer func() {
		cancelDeleter()
		<-deleteFinished
	}()
	testwait.Until(t, "the DELETE to hold ROW EXCLUSIVE and wait for the process row", func() (bool, bool) {
		select {
		case err := <-deleted:
			t.Fatalf("the DELETE finished before its row was released: %v", err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (
				select 1 from pg_locks where pid = $1 and relation = 'public.server_processes'::regclass
				  and mode = 'RowExclusiveLock' and granted)
				and $2::integer = any(pg_blocking_pids($1))
		`, deletePID, holderPID).Scan(&waiting); err != nil {
			t.Fatalf("read the DELETE's staged relation and row locks: %v", err)
		}
		return waiting, waiting
	})

	through := migrationsThrough(t, ownerLockGateRetiredVersion)
	migrated := make(chan error, 1)
	go func() { migrated <- database.migrate(ctx, through) }()
	finished, migrationErr := awaitGateRetirementOrLock(t, ctx, database, "server_processes", migrated)
	if finished {
		t.Fatalf("the migration finished while the DELETE still held ROW EXCLUSIVE: %v", migrationErr)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the row so the real last-live trigger can run: %v", err)
	}
	deleteErr := testwait.Receive(t, "the deregistration and its last-live trigger", deleted)
	migrationErr = testwait.Receive(t, "the migration after deregistration", migrated)
	t.Logf("deregistration backend %d", deletePID)
	for _, result := range []struct {
		name string
		err  error
	}{
		{"deregistration", deleteErr},
		{"gate retirement", migrationErr},
	} {
		if result.err == nil {
			t.Logf("%s SQLSTATE=00000", result.name)
			continue
		}
		var pgErr *pgconn.PgError
		if errors.As(result.err, &pgErr) {
			t.Logf("%s SQLSTATE=%s detail=%s where=%s", result.name, pgErr.Code, pgErr.Detail, pgErr.Where)
		}
		t.Errorf("%s failed: %v", result.name, result.err)
	}
	if migrationErr == nil {
		if got := schemaVersion(t, database); got != ownerLockGateRetiredVersion {
			t.Errorf("schema version = %d, want %d", got, ownerLockGateRetiredVersion)
		}
	}
	if deleteErr == nil {
		var exists bool
		var lastLive *time.Time
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from server_processes where instance = $1), last_live_at
			from dashboard_builds where build = 'deleted-build'`, instance).Scan(&exists, &lastLive); err != nil {
			t.Fatalf("read the committed deregistration and last-live stamp: %v", err)
		}
		if exists || lastLive == nil || !lastLive.After(before) {
			t.Errorf("process still exists=%t, last_live_at=%v; want no process and a stamp after %v", exists, lastLive, before)
		}
	}
}
