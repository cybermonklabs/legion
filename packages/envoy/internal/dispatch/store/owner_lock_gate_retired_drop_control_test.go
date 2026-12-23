package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Unlike the positive test's ACCESS EXCLUSIVE mark holder, this control holds ACCESS SHARE,
// starts the real migration with only the three drops appended, and waits for its DROP TABLE
// ACCESS EXCLUSIVE request before starting the old call. The old call must queue behind that
// request, not behind pgmigrate's preliminary SHARE UPDATE EXCLUSIVE first lock.
func TestDroppingTheLegacyObjectsBreaksAnInFlightLastReleaseOwnerLockCall(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	underLocking(database, 30*time.Second)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `lock table public.owner_lock_legacy_mark in access share mode`); err != nil {
		t.Fatalf("hold the mark before the control's DROP: %v", err)
	}
	var markerOID uint32
	if err := holder.QueryRow(ctx, `select 'public.owner_lock_legacy_mark'::regclass::oid`).Scan(&markerOID); err != nil {
		t.Fatalf("read the marker relation before its DROP: %v", err)
	}
	holderPID := int32(InnerConnForTest(holder).PgConn().PID())
	type markerLock struct {
		PID      int32
		Mode     string
		Granted  bool
		Blockers []int32
	}
	var lastLocks []markerLock
	readLocks := func() []markerLock {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select pid, mode, granted, pg_blocking_pids(pid)
			from pg_locks where relation = $1::oid
				and database = (select oid from pg_database where datname = current_database())
			order by pid, mode`, markerOID)
		if err != nil {
			t.Fatalf("read marker locks: %v; last observed locks=%+v", err, lastLocks)
		}
		locks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (markerLock, error) {
			var lock markerLock
			err := row.Scan(&lock.PID, &lock.Mode, &lock.Granted, &lock.Blockers)
			return lock, err
		})
		if err != nil {
			t.Fatalf("scan marker locks: %v; last observed locks=%+v", err, lastLocks)
		}
		lastLocks = locks
		return locks
	}

	through := migrationsThrough(t, ownerLockGateRetiredVersion)
	const migrationPath = "migrations/20261221082654_owner_lock_gate_retired.up.sql"
	const drops = `
	drop function public.owner_lock_fleet(double precision, double precision);
	drop function public.owner_lock_fleet_read(double precision, double precision);
	drop table public.owner_lock_legacy_mark;
	`
	through[migrationPath].Data = append(through[migrationPath].Data, drops...)
	migrated := make(chan error, 1)
	go func() { migrated <- database.migrate(ctx, through) }()
	var runnerPID int32
	testwait.Until(t, "the real runner's DROP TABLE to queue ACCESS EXCLUSIVE, not its preliminary SHARE UPDATE EXCLUSIVE", func() ([]markerLock, bool) {
		select {
		case err := <-migrated:
			t.Fatalf("the control migration ended before its DROP queued: %v; last marker locks=%+v", err, lastLocks)
		default:
		}
		locks := readLocks()
		for _, lock := range locks {
			if lock.Mode == "AccessExclusiveLock" && !lock.Granted && slices.Contains(lock.Blockers, holderPID) {
				runnerPID = lock.PID
				t.Logf("phase DROP queued: holder=%d, runner=%d, marker locks=%+v", holderPID, runnerPID, locks)
				return locks, true
			}
		}
		return locks, false
	})

	oldCall, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	oldPID := int32(InnerConnForTest(oldCall).PgConn().PID())
	answered := make(chan error, 1)
	callCtx, cancelCall := context.WithCancel(ctx)
	callFinished := make(chan struct{})
	// The old call's goroutine alone uses its transaction, and rolls it back.
	go func() {
		defer close(callFinished)
		const exclusive = `select locked_key, legacy_fleet from public.owner_lock('exclusive', $1, $2::text[], $3, $4) as owner_lock`
		rows, err := oldCall.Query(callCtx, exclusive, OwnerLockNamespace, []string{"issue:TEST-1"}, 600.0, 3600.0)
		if err == nil {
			_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (bool, error) {
				var key *string
				var legacy bool
				err := row.Scan(&key, &legacy)
				return legacy, err
			})
		}
		_ = oldCall.Rollback(context.Background())
		answered <- err
	}()
	// A failure below cancels the old call and waits for its goroutine, which rolls the old call
	// back, so the test's goroutine never touches the transaction while the call is in its query.
	defer func() {
		cancelCall()
		<-callFinished
	}()
	testwait.Until(t, "the old body's ACCESS SHARE to queue behind the pending DROP", func() ([]markerLock, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the old call ended before queuing behind DROP: %v; last marker locks=%+v", err, lastLocks)
		default:
		}
		locks := readLocks()
		var dropWaiting, callWaiting bool
		for _, lock := range locks {
			if lock.PID == runnerPID && lock.Mode == "AccessExclusiveLock" && !lock.Granted && slices.Contains(lock.Blockers, holderPID) {
				dropWaiting = true
			}
			if lock.PID == oldPID && lock.Mode == "AccessShareLock" && !lock.Granted && slices.Contains(lock.Blockers, runnerPID) {
				callWaiting = true
			}
		}
		if dropWaiting && callWaiting {
			t.Logf("phase old call queued: holder=%d, runner=%d, old call=%d, marker locks=%+v", holderPID, runnerPID, oldPID, locks)
		}
		return locks, dropWaiting && callWaiting
	})

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the ACCESS SHARE holder ahead of DROP: %v", err)
	}
	if err := testwait.Receive(t, "the real drop-migration to commit", migrated); err != nil {
		t.Fatalf("the control migration failed instead of committing its drops: %v; last marker locks=%+v", err, lastLocks)
	}
	if got := schemaVersion(t, database); got != ownerLockGateRetiredVersion {
		t.Fatalf("schema version = %d, want %d", got, ownerLockGateRetiredVersion)
	}
	callErr := testwait.Receive(t, "the old body after DROP committed", answered)
	var pgErr *pgconn.PgError
	if !errors.As(callErr, &pgErr) || pgErr.Code != "42P01" {
		t.Fatalf("the old body after the real DROP-migration returned %v, want SQLSTATE 42P01; last marker locks=%+v", callErr, lastLocks)
	}
	t.Logf("phase after commit: old call=%d SQLSTATE=%s error=%v detail=%s where=%s", oldPID, pgErr.Code, callErr, pgErr.Detail, pgErr.Where)
}
