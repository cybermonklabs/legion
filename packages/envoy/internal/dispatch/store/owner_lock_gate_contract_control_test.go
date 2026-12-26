package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

const ownerLockGateContractDrainBypass = "migrations/20261226053908_owner_lock_gate_contract_drain_bypass_control.up.sql"

func TestTheOwnerLockGateContractDrainBypassBreaksTheStagedOldBody(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	underLocking(database, 30*time.Second)
	call := stageOwnerLockGateCall(t, database)
	if err := database.MigrateThrough(ctx, ownerLockGateContractPredecessor(t)); err != nil {
		t.Fatalf("commit the retirement while the real old body can resume: %v", err)
	}
	marker, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer marker.Rollback(context.Background())
	if _, err := marker.Exec(ctx, `lock table public.owner_lock_legacy_mark in access share mode`); err != nil {
		t.Fatalf("hold the mark so the control's DROP queues: %v", err)
	}
	markerPID := InnerConnForTest(marker).PgConn().PID()

	private := migrationsThrough(t, ownerLockGateContractVersion)
	contract := "migrations/" + ownerLockGateContractMigration
	private[ownerLockGateContractDrainBypass] = private[contract]
	delete(private, contract)
	finished := make(chan error, 1)
	go func() { finished <- database.migrate(ctx, private) }()

	runnerPID := testwait.Until(t, "the bypassed runner's own DROP to queue ACCESS EXCLUSIVE behind the mark's holder, past its preliminary SHARE UPDATE EXCLUSIVE", func() (int32, bool) {
		select {
		case err := <-finished:
			t.Fatalf("the bypass ended before its DROP queued: %v", err)
		default:
		}
		var pid int32
		var preliminary, dropping bool
		err := database.Pool.QueryRow(ctx, `select r.pid,
			exists (select from pg_locks where pid = r.pid and relation = 'public.owner_lock_legacy_mark'::regclass
				and mode = 'ShareUpdateExclusiveLock' and granted),
			exists (select from pg_locks where pid = r.pid and relation = 'public.owner_lock_legacy_mark'::regclass
				and mode = 'AccessExclusiveLock' and not granted and $2::integer = any(pg_blocking_pids(r.pid)))
			from (select pid `+migrationKeyRows+` and granted) r`, migrationLockKey, int32(markerPID)).Scan(&pid, &preliminary, &dropping)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the bypassed runner's locks on the mark: %v", err)
		}
		return pid, preliminary && dropping
	})
	t.Logf("drain-bypass control: runner %d holds the preliminary ShareUpdateExclusiveLock and queues its DROP's AccessExclusiveLock behind holder %d", runnerPID, markerPID)

	if err := marker.Rollback(ctx); err != nil {
		t.Fatalf("release the mark ahead of the control's DROP: %v", err)
	}
	if err := testwait.Receive(t, "the bypassed drops to commit", finished); err != nil {
		t.Fatalf("the control's own drops failed instead of committing: %v", err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatalf("the bypass control did not drop the compatibility objects: %v", err)
	}
	err = call.finish(t)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || (pgErr.Code != "42P01" && pgErr.Code != "42883") {
		t.Fatalf("the resumed real old body answered %v, want SQLSTATE 42P01 or 42883 for its removed helper", err)
	}
	t.Logf("drain-bypass control: the resumed old body on backend %d answered SQLSTATE=%s where=%s: %v", call.pid, pgErr.Code, pgErr.Where, err)
}

func TestTheOwnerLockGateContractCatalogCheckRejectsOmittedDrops(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	private := migrationsThrough(t, ownerLockGateContractVersion)
	private["migrations/"+ownerLockGateContractMigration] = &fstest.MapFile{Data: []byte("select 1;")}
	if err := database.migrate(ctx, private); err != nil {
		t.Fatalf("apply the omitted-drop control: %v", err)
	}
	err := ownerLockGateContractCatalogError(ctx, database)
	if err == nil {
		t.Fatal("the catalog check passed a contraction whose drops were omitted")
	}
	for _, object := range []string{
		"public.owner_lock_fleet(double precision,double precision)",
		"public.owner_lock_fleet_read(double precision,double precision)",
		"public.owner_lock_legacy_mark",
	} {
		if !strings.Contains(err.Error(), object) {
			t.Errorf("the catalog check does not name the retained %s: %v", object, err)
		}
	}
	t.Logf("omitted-drop control: %v", err)
}

func TestTheOwnerLockGateContractHarnessDetectsTheFleetTableDeadlock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	database.locking.Timeout = 30 * time.Second
	seedOwnerLockGateContractBuild(t, database)
	ready, proceed := make(chan struct{}), make(chan struct{})
	database.afterOwnerLockGateContractDrain = func(ctx context.Context, tx pgx.Tx) error {
		close(ready)
		select {
		case <-proceed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	private := migrationsThrough(t, ownerLockGateContractVersion)
	contract := "migrations/" + ownerLockGateContractMigration
	private[contract] = &fstest.MapFile{Data: append([]byte(
		"set local deadlock_timeout = '100ms';\nset local lock_timeout = '0';\n"+
			"lock table public.server_processes in access exclusive mode;\n"+
			"lock table public.dashboard_builds in access exclusive mode;\n"), private[contract].Data...)}
	migrated := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		migrated <- database.migrate(ctx, private)
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	testwait.Receive(t, "the planted contract to pass its drain", ready)

	reader, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.Background())
	if _, err := reader.Exec(ctx, `
		set local deadlock_timeout = '100ms';
		set local lock_timeout = '20s';
		set local statement_timeout = '20s';
		lock table public.dashboard_builds in access share mode`); err != nil {
		t.Fatalf("stage the retiredBuild read's first relation lock: %v", err)
	}
	readerPID := InnerConnForTest(reader).PgConn().PID()
	close(proceed)

	runnerPID := testwait.Until(t, "the planted contract to hold server_processes and queue behind the staged retiredBuild read", func() (int32, bool) {
		select {
		case err := <-migrated:
			t.Fatalf("the planted contract ended before its lock schedule: %v", err)
		default:
		}
		var pid int32
		var held, waiting bool
		err := database.Pool.QueryRow(ctx, `select r.pid,
			exists (select from pg_locks where pid = r.pid and relation = 'public.server_processes'::regclass
				and mode = 'AccessExclusiveLock' and granted),
			exists (select from pg_locks where pid = r.pid and relation = 'public.dashboard_builds'::regclass
				and mode = 'AccessExclusiveLock' and not granted and $2::integer = any(pg_blocking_pids(r.pid)))
			from (select pid `+migrationKeyRows+` and granted) r`, migrationLockKey, int32(readerPID)).Scan(&pid, &held, &waiting)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the planted contract's fleet-table locks: %v", err)
		}
		return pid, held && waiting
	})

	readErr := readRetiredBuildForOwnerLockGateContract(ctx, reader)
	_ = reader.Rollback(context.Background())
	migrationErr := testwait.Receive(t, "the planted contract to end", migrated)
	deadlocked := false
	for _, result := range []struct {
		name string
		err  error
	}{{"retiredBuild read", readErr}, {"planted contract", migrationErr}} {
		var pgErr *pgconn.PgError
		switch {
		case errors.As(result.err, &pgErr):
			t.Logf("fleet-table control: %s SQLSTATE=%s detail=%s where=%s", result.name, pgErr.Code, pgErr.Detail, pgErr.Where)
			deadlocked = deadlocked || pgErr.Code == "40P01"
		case result.err != nil:
			t.Fatalf("the control's %s failed with no PostgreSQL diagnosis: %v", result.name, result.err)
		}
	}
	if !deadlocked {
		t.Fatalf("the planted fleet-table lock order produced no 40P01: runner %d, reader %d, read=%v, migration=%v", runnerPID, readerPID, readErr, migrationErr)
	}
}
