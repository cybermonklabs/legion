package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type messageIDMigrationLock struct {
	relation string
	mode     string
	granted  bool
}

func TestTheMessageIDMigrationLocksTheHoldBeforeEventsUntilCommit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	version := messageIDValuesVersion(t)
	database := openMigratedTestStore(t, version-1)
	migrations := shippedMigrations(t)
	migrationIndex := -1
	for index, migration := range migrations {
		if migration.Version == version {
			migrationIndex = index
			break
		}
	}
	if migrationIndex < 0 {
		t.Fatalf("the embedded set does not hold companion migration %d", version)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.WithoutCancel(ctx))
	if _, err := holder.Exec(ctx, `select holder from duty_holds limit 1`); err != nil {
		t.Fatalf("hold a conflicting duty_holds read: %v", err)
	}
	holderPID := holder.Conn().PgConn().PID()

	migrationTx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer migrationTx.Rollback(context.WithoutCancel(ctx))
	migrationPID := migrationTx.Conn().PgConn().PID()
	migrated := make(chan error, 1)
	migrationDone := make(chan struct{})
	go func() {
		defer close(migrationDone)
		migrated <- database.locking.Exec(ctx, migrationTx, migrations[migrationIndex], database.Pool.Config().BeforeConnect)
	}()
	defer func() {
		cancel()
		_ = holder.Rollback(context.WithoutCancel(ctx))
		testwait.Receive(t, "the companion migration to return during cleanup", migrationDone)
		_ = migrationTx.Rollback(context.WithoutCancel(ctx))
	}()

	readLocks := func(includeWaiting bool) []messageIDMigrationLock {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select c.relname, l.mode, l.granted
			from pg_locks l join pg_class c on c.oid = l.relation
			where l.pid = $1 and l.locktype = 'relation'
				and l.relation in ('public.duty_holds'::regclass, 'public.events'::regclass)
				and ($2::boolean or l.granted)
			order by c.relname, l.mode
		`, migrationPID, includeWaiting)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var locks []messageIDMigrationLock
		for rows.Next() {
			var lock messageIDMigrationLock
			if err := rows.Scan(&lock.relation, &lock.mode, &lock.granted); err != nil {
				t.Fatal(err)
			}
			locks = append(locks, lock)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return locks
	}
	hasLock := func(locks []messageIDMigrationLock, relation, mode string, granted bool) bool {
		t.Helper()
		for _, lock := range locks {
			if lock.relation == relation && lock.mode == mode && lock.granted == granted {
				return true
			}
		}
		return false
	}

	waiting := testwait.UntilBeforeAnswer(t,
		"the identified migration backend to wait for duty_holds behind the reader",
		"the actual companion migration", migrated,
		func() ([]messageIDMigrationLock, bool) {
			locks := readLocks(true)
			blockedByHolder := false
			if err := database.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, holderPID, migrationPID).Scan(&blockedByHolder); err != nil {
				t.Fatal(err)
			}
			return locks, blockedByHolder && hasLock(locks, "duty_holds", "AccessExclusiveLock", false)
		})
	if hasLock(waiting, "events", "ShareRowExclusiveLock", false) || hasLock(waiting, "events", "ShareRowExclusiveLock", true) ||
		hasLock(waiting, "events", "AccessExclusiveLock", false) || hasLock(waiting, "events", "AccessExclusiveLock", true) {
		t.Fatalf("while waiting for duty_holds, backend %d already requested or held an events write lock: %+v", migrationPID, waiting)
	}

	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the duty_holds reader: %v", err)
	}
	if err := testwait.Receive(t, "the actual companion SQL to finish in its open transaction", migrated); err != nil {
		t.Fatalf("apply the companion migration: %v", err)
	}
	assertHeld := func() {
		t.Helper()
		locks := readLocks(false)
		if !hasLock(locks, "duty_holds", "AccessExclusiveLock", true) {
			t.Errorf("open migration transaction does not hold duty_holds ACCESS EXCLUSIVE: %+v", locks)
		}
		if !hasLock(locks, "events", "ShareRowExclusiveLock", true) {
			t.Errorf("open migration transaction does not hold events SHARE ROW EXCLUSIVE: %+v", locks)
		}
		if hasLock(locks, "events", "AccessExclusiveLock", true) {
			t.Errorf("open migration transaction holds forbidden events ACCESS EXCLUSIVE: %+v", locks)
		}
	}
	assertHeld()
	var open bool
	if err := migrationTx.QueryRow(ctx, `select true`).Scan(&open); err != nil || !open {
		t.Fatalf("keep the migration transaction open after its SQL: open = %t, error %v", open, err)
	}
	assertHeld()
	if err := migrationTx.Commit(ctx); err != nil {
		t.Fatalf("commit the migration transaction: %v", err)
	}
	if locks := readLocks(true); len(locks) != 0 {
		t.Errorf("backend %d retains duty_holds/events locks after commit: %+v", migrationPID, locks)
	}
}
