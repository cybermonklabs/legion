package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func seedOwnerLockGateContractBuild(t *testing.T, database *Store) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), `
		insert into dashboard_builds (build, entry, owner_lock_protocol, first_started_at, last_started_at, last_live_at)
		values ('contract-live-build', '/assets/index-contract-live.js', $1,
			now(), now(), now() - interval '2 hours')`, OwnerLockProtocol); err != nil {
		t.Fatalf("seed the retiredBuild fixture: %v", err)
	}
}

func readRetiredBuildForOwnerLockGateContract(ctx context.Context, tx pgx.Tx) error {
	var entry string
	var retired bool
	err := tx.QueryRow(ctx, `
		select b.entry,
			b.entry <> '' and b.entry <> $2
			and b.first_started_at < now() - make_interval(secs => $3)
			and not exists (
				select 1 from dashboard_builds o
				where o.build <> b.build
				  and greatest(o.last_started_at, o.last_live_at) >= now() - make_interval(secs => $3))
			and not exists (
				select 1 from server_processes p
				where p.dashboard_build <> b.build and p.dashboard_build <> ''
				  and p.heartbeat_at >= now() - make_interval(secs => $3))
		from dashboard_builds b
		where b.build = $1`, "contract-live-build", "/assets/index-page.js", 3600.0).Scan(&entry, &retired)
	if err != nil {
		return err
	}
	if entry != "/assets/index-contract-live.js" || retired {
		return fmt.Errorf("retiredBuild returned entry=%q retired=%t, want /assets/index-contract-live.js and false", entry, retired)
	}
	return nil
}

func overlapOwnerLockGateContract(t *testing.T, database *Store) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	runner, pid := singleConnection(t, database)
	runner.locking.Timeout = 30 * time.Second
	ready, proceed := make(chan struct{}), make(chan struct{})
	runner.afterOwnerLockGateContractDrain = func(ctx context.Context, tx pgx.Tx) error {
		close(ready)
		select {
		case <-proceed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	migrated := startOwnerLockGateContract(t, ctx, runner)
	testwait.Receive(t, "the contraction to pass its drain before any concurrency operation starts", ready)

	marker, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = marker.Rollback(context.Background()) })
	if _, err := marker.Exec(ctx, `lock table public.owner_lock_legacy_mark in access share mode`); err != nil {
		t.Fatalf("hold the mark so the real DROP overlaps the concurrent operation: %v", err)
	}
	close(proceed)
	if err, early := awaitBlockedBy(t, database, InnerConnForTest(marker).PgConn().PID(), pid, migrated); early {
		t.Fatalf("contraction ended before its real drops overlapped the operation: %v", err)
	}
	var dropping, preliminary bool
	if err := database.Pool.QueryRow(ctx, `select
		exists (select from pg_locks where pid = $1 and relation = 'public.owner_lock_legacy_mark'::regclass
			and mode = 'AccessExclusiveLock' and not granted),
		exists (select from pg_locks where pid = $1 and relation = 'public.owner_lock_legacy_mark'::regclass
			and mode = 'ShareUpdateExclusiveLock' and granted)`, int32(pid)).Scan(&dropping, &preliminary); err != nil {
		t.Fatalf("read the contraction backend's locks on the mark: %v", err)
	}
	if !dropping || !preliminary {
		t.Fatalf("contraction backend %d: actual DROP waiting = %t, preliminary granted = %t", pid, dropping, preliminary)
	}
	return func() {
		if err := marker.Rollback(ctx); err != nil {
			t.Fatalf("release the mark after the concurrent operation: %v", err)
		}
		if err := testwait.Receive(t, "the actual contraction drops after the concurrent operation", migrated); err != nil {
			t.Fatalf("contraction failed: %v", err)
		}
		if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
			t.Fatalf("after concurrent contraction: %v", err)
		}
	}
}

func TestTheOwnerLockGateContractAndARetiredBuildReadBothFinish(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	seedOwnerLockGateContractBuild(t, database)
	finish := overlapOwnerLockGateContract(t, database)
	ctx := testwait.Context(t)
	reader, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.Background())
	if err := readRetiredBuildForOwnerLockGateContract(ctx, reader); err != nil {
		t.Fatalf("preceding-release retiredBuild read during contraction: %v", err)
	}
	if err := reader.Commit(ctx); err != nil {
		t.Fatalf("commit the retiredBuild read: %v", err)
	}
	finish()
}

func TestTheOwnerLockGateContractAndAHeartbeatBothFinish(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	ctx := testwait.Context(t)
	var instance string
	var before time.Time
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'contract-heartbeat', $1, now() - interval '1 second')
		returning instance::text, heartbeat_at`, OwnerLockProtocol).Scan(&instance, &before); err != nil {
		t.Fatalf("seed the live process for the heartbeat: %v", err)
	}
	finish := overlapOwnerLockGateContract(t, database)
	heartbeat, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer heartbeat.Rollback(context.Background())
	if _, err := heartbeat.Exec(ctx, `select pg_advisory_xact_lock($1)`, processRegistryLock); err != nil {
		t.Fatalf("take the registry advisory lock: %v", err)
	}
	var live bool
	if err := heartbeat.QueryRow(ctx, `
		select heartbeat_at > clock_timestamp() - make_interval(secs => $2)
		from server_processes where instance = $1`, instance, 15.0).Scan(&live); err != nil {
		t.Fatalf("read process liveness: %v", err)
	}
	if !live {
		t.Fatal("the seeded process is not live before its heartbeat")
	}
	updated, err := heartbeat.Exec(ctx, `update server_processes set heartbeat_at = now() where instance = $1`, instance)
	if err != nil {
		t.Fatalf("real heartbeat UPDATE during contraction: %v", err)
	}
	if updated.RowsAffected() != 1 {
		t.Fatalf("heartbeat updated %d rows, want 1", updated.RowsAffected())
	}
	if err := heartbeat.Commit(ctx); err != nil {
		t.Fatalf("commit the heartbeat: %v", err)
	}
	var after time.Time
	if err := database.Pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, instance).Scan(&after); err != nil {
		t.Fatalf("read the committed heartbeat: %v", err)
	}
	if !after.After(before) {
		t.Fatalf("heartbeat_at = %v, want after %v", after, before)
	}
	finish()
}

func TestTheOwnerLockGateContractAndAProcessDeletionBothFinish(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	ctx := testwait.Context(t)
	seedOwnerLockGateContractBuild(t, database)
	var before time.Time
	if err := database.Pool.QueryRow(ctx, `select last_live_at from dashboard_builds where build = 'contract-live-build'`).Scan(&before); err != nil {
		t.Fatalf("read the build's initial last_live_at: %v", err)
	}
	var instance string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, dashboard_build, owner_lock_protocol)
		values (gen_random_uuid(), 'contract-live-build', 'contract-live-build', $1)
		returning instance::text`, OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("seed the process to delete: %v", err)
	}
	finish := overlapOwnerLockGateContract(t, database)
	deleted, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, instance)
	if err != nil {
		t.Fatalf("real process DELETE and last-live trigger during contraction: %v", err)
	}
	if deleted.RowsAffected() != 1 {
		t.Fatalf("process deletion affected %d rows, want 1", deleted.RowsAffected())
	}
	var remains bool
	var after *time.Time
	if err := database.Pool.QueryRow(ctx, `
		select exists (select from server_processes where instance = $1), last_live_at
		from dashboard_builds where build = 'contract-live-build'`, instance).Scan(&remains, &after); err != nil {
		t.Fatalf("read the deleted process and updated last_live_at: %v", err)
	}
	if remains || after == nil || !after.After(before) {
		t.Fatalf("deleted process remains = %t, last_live_at = %v, want absent and after %v", remains, after, before)
	}
	finish()
}
