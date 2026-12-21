package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// processRegistryLock is processes.registryLock, which this package cannot import, spelled again.
const processRegistryLock int64 = 0x4450524F43524547

// Registration.renew holds the registry advisory lock, reads its row's liveness, and then
// updates heartbeat_at in the same transaction. Stage the migration between that SELECT and
// UPDATE. SHARE ROW EXCLUSIVE permits the SELECT and never upgrades; the migration can commit
// before the UPDATE. A control that drops a trigger instead upgrades to ACCESS EXCLUSIVE while
// holding SHARE ROW EXCLUSIVE, closing a cycle with the UPDATE's ROW EXCLUSIVE request.
func TestTheGateRetirementAndAHeartbeatBothFinish(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	underLocking(database, 30*time.Second)
	var instance string
	var before time.Time
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'heartbeat-build', $1, now() - interval '1 second')
		returning instance::text, heartbeat_at`, OwnerLockProtocol).Scan(&instance, &before); err != nil {
		t.Fatalf("seed the heartbeat's live process: %v", err)
	}
	heartbeat, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = heartbeat.Rollback(context.Background()) }()
	if _, err := heartbeat.Exec(ctx, `
		set local deadlock_timeout = '100ms';
		set local lock_timeout = '20s';
		set local statement_timeout = '20s'`); err != nil {
		t.Fatalf("bound the staged heartbeat: %v", err)
	}
	if _, err := heartbeat.Exec(ctx, `select pg_advisory_xact_lock($1)`, processRegistryLock); err != nil {
		t.Fatalf("take the heartbeat's registry lock: %v", err)
	}
	// The SELECT and UPDATE below are Registration.renew's live-row path in processes.go;
	// the test enlarges only their time bounds so the arranged migration wait can be observed.
	var live bool
	if err := heartbeat.QueryRow(ctx, `
		select heartbeat_at > clock_timestamp() - make_interval(secs => $2)
		from server_processes where instance = $1`, instance, 15.0).Scan(&live); err != nil {
		t.Fatalf("read the heartbeat's liveness: %v", err)
	}
	if !live {
		t.Fatal("the seeded process is not live before its heartbeat")
	}

	through := migrationsThrough(t, ownerLockGateRetiredVersion)
	migrated := make(chan error, 1)
	go func() { migrated <- database.migrate(ctx, through) }()
	migrationDone, migrationErr := awaitGateRetirementOrLock(t, ctx, database, "server_processes", migrated)

	heartbeatPID := InnerConnForTest(heartbeat).PgConn().PID()
	updated, heartbeatErr := heartbeat.Exec(ctx, `update server_processes set heartbeat_at = now() where instance = $1`, instance)
	if heartbeatErr == nil {
		if updated.RowsAffected() != 1 {
			t.Errorf("the heartbeat updated %d rows, want 1", updated.RowsAffected())
		}
		heartbeatErr = heartbeat.Commit(ctx)
	}
	_ = heartbeat.Rollback(context.Background())
	if !migrationDone {
		migrationErr = testwait.Receive(t, "the migration after the heartbeat", migrated)
	}
	t.Logf("heartbeat backend %d", heartbeatPID)
	for _, result := range []struct {
		name string
		err  error
	}{
		{"heartbeat", heartbeatErr},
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
	if heartbeatErr == nil {
		var after time.Time
		if err := database.Pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, instance).Scan(&after); err != nil {
			t.Fatalf("read the committed heartbeat: %v", err)
		}
		if !after.After(before) {
			t.Errorf("heartbeat_at = %v, want after %v", after, before)
		}
	}
}
