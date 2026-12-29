package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheOwnerLockGateContractCatalogCheckRejectsOmittedDrops(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
	private := migrationsThrough(t, ownerLockGateContractVersion)
	private["migrations/"+ownerLockGateContractMigration] = &fstest.MapFile{Data: []byte("select 1;")}
	if err := database.migrate(ctx, private); err != nil {
		t.Fatal(err)
	}
	err := ownerLockGateContractCatalogError(ctx, database)
	if err == nil {
		t.Fatal("the catalog check accepted omitted drops")
	}
	for _, object := range []string{"public.owner_lock_fleet(double precision,double precision)", "public.owner_lock_fleet_read(double precision,double precision)", "public.owner_lock_legacy_mark"} {
		if !strings.Contains(err.Error(), object) {
			t.Errorf("the catalog check did not find %s: %v", object, err)
		}
	}
	t.Logf("omitted-drop control: %v", err)
}

func TestTheOwnerLockGateContractDrainBypassBreaksTheStagedOldBody(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	call := stageOwnerLockGateCall(t, database)
	if err := database.MigrateThrough(ctx, ownerLockGateContractPredecessor(t)); err != nil {
		t.Fatal(err)
	}
	private := migrationsThrough(t, ownerLockGateContractVersion)
	contract := "migrations/" + ownerLockGateContractMigration
	private["migrations/20261229070052_owner_lock_gate_contract_drain_bypass_control.up.sql"] = private[contract]
	delete(private, contract)
	if err := database.migrate(ctx, private); err != nil {
		t.Fatal(err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatal(err)
	}
	err := call.finish(t)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || (pgErr.Code != "42P01" && pgErr.Code != "42883") {
		t.Fatalf("the resumed old body answered %v, want a missing helper or relation", err)
	}
	t.Logf("drain-bypass control: SQLSTATE=%s where=%s error=%v", pgErr.Code, pgErr.Where, err)
}

func TestTheOwnerLockGateContractHarnessDetectsTheFleetTableDeadlock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
	seedOwnerLockGateContractBuild(t, database)
	reader, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.Background())
	if _, err := reader.Exec(ctx, `lock table public.dashboard_builds in access share mode`); err != nil {
		t.Fatal(err)
	}
	private := migrationsThrough(t, ownerLockGateContractVersion)
	contract := "migrations/" + ownerLockGateContractMigration
	private[contract] = &fstest.MapFile{Data: append([]byte("set local lock_timeout = '0';\n"+
		"lock table public.server_processes in access exclusive mode;\nlock table public.dashboard_builds in access exclusive mode;\n"), private[contract].Data...)}
	migrations, err := pgmigrate.LoadBuilt(private, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	migration := migrations[slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Name == ownerLockGateContractMigration })]
	runner, pid := singleConnection(t, database)
	runner.locking.Timeout = 30 * time.Second
	finished := make(chan error, 1)
	go func() {
		_, err := runner.applyMigrationOnce(ctx, runner.locking, migrations, migration)
		finished <- err
	}()
	if err, early := awaitBlockedBy(t, database, reader.Conn().PgConn().PID(), pid, finished); early {
		t.Fatalf("the planted contraction did not wait on dashboard_builds: %v", err)
	}
	var held bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks
		where pid = $1 and relation = 'public.server_processes'::regclass and mode = 'AccessExclusiveLock' and granted)`, int32(pid)).Scan(&held); err != nil || !held {
		t.Fatalf("the planted contraction holds server_processes = %t: %v", held, err)
	}
	readErr := readRetiredBuildForOwnerLockGateContract(ctx, reader)
	_ = reader.Rollback(context.Background())
	migrationErr := testwait.Receive(t, "the planted contraction to finish", finished)
	deadlocked := false
	for _, err := range []error{readErr, migrationErr} {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			t.Logf("fleet-table-deadlock control: SQLSTATE=%s detail=%s", pgErr.Code, pgErr.Detail)
			deadlocked = deadlocked || pgErr.Code == "40P01"
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if !deadlocked {
		t.Fatalf("the planted lock order produced no 40P01: read=%v, migration=%v", readErr, migrationErr)
	}
}
