package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldWhileWaiting struct {
	PID      uint32
	Holds    bool
	Started  *time.Time
	Age      time.Duration
	Observed time.Time
}

func runnerHoldsWhileItWaits(t *testing.T, store *Store, waited, mode, read string) heldWhileWaiting {
	t.Helper()
	ctx := context.Background()
	return testwait.Until(t, fmt.Sprintf("a session to queue for %s's %s", waited, mode), func() (heldWhileWaiting, bool) {
		reading := heldWhileWaiting{Observed: time.Now()}
		var ageMicros int64
		err := store.Pool.QueryRow(ctx, `
			with locks as materialized (select * from pg_locks)
			select w.pid, exists(select 1 from locks h where h.pid = w.pid and h.granted
				and h.relation = $3::regclass and h.mode = 'AccessExclusiveLock'), w.waitstart,
				coalesce((extract(epoch from clock_timestamp() - w.waitstart) * 1000000)::bigint, 0)
			from locks w where w.relation = $1::regclass and w.mode = $2 and not w.granted
				and w.database = (select oid from pg_database where datname = current_database())
			limit 1
		`, waited, mode, read).Scan(&reading.PID, &reading.Holds, &reading.Started, &ageMicros)
		reading.Age = time.Duration(ageMicros) * time.Microsecond
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return reading, false
		case err != nil:
			t.Fatalf("read pg_locks: %v", err)
		}
		return reading, true
	})
}

func logLockProbeDuration(t *testing.T, store *Store, waiting heldWhileWaiting) {
	t.Helper()
	elapsed := waiting.Age + time.Since(waiting.Observed)
	if waiting.Started == nil {
		t.Log("store lock probe: UNKNOWN (missing PostgreSQL wait start)")
		return
	}
	var sameWait bool
	err := store.Pool.QueryRow(context.Background(), `
		select exists(select 1 from pg_locks where pid = $1 and waitstart = $2 and not granted)
	`, waiting.PID, *waiting.Started).Scan(&sameWait)
	if err != nil || !sameWait {
		t.Logf("store lock probe: UNKNOWN (original wait ended or lookup failed: %v)", err)
		return
	}
	t.Logf("store lock probe: duration=%s same_wait=%t", elapsed, sameWait)
}

func readWhileTheRunnerWaits(t *testing.T, store *Store, read string) int {
	t.Helper()
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of %s and schema_migrations: %v", read, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local lock_timeout = '1ms'"); err != nil {
		t.Fatalf("bound the read's lock waits: %v", err)
	}
	var rows, version int
	if err := tx.QueryRow(ctx, "select count(*) from "+read).Scan(&rows); err != nil {
		t.Fatalf("while the runner waited, a read of %s waited for a lock, which a read must not while the runner waits on another table: %v", read, err)
	}
	if err := tx.QueryRow(ctx, "select max(version) from schema_migrations").Scan(&version); err != nil {
		t.Fatalf("while the runner waited, a read of schema_migrations waited for a lock, which a read must not while the runner waits on another table: %v", err)
	}
	return version
}

func TestSearchMigrationsLockOneTableAtATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 55)
	store.locking.RetryBudget = threeAttempts
	fake := underLocking(store, 2*time.Second)
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, "select count(*) from messages"); err != nil {
		t.Fatalf("hold messages: %v", err)
	}

	migrated := make(chan error, 1)
	go func() { migrated <- store.Migrate(ctx) }()

	waiting := runnerHoldsWhileItWaits(t, store, "messages", "AccessExclusiveLock", "issues")
	if waiting.Holds {
		t.Fatalf("while the runner (pid %d) waited for messages, it held issues' ACCESS EXCLUSIVE lock, which a read of issues waits behind", waiting.PID)
	}
	if version := readWhileTheRunnerWaits(t, store, "issues"); version != 60 {
		t.Errorf("while the runner waited for messages, schema_migrations was at %d, want 60 (0056-0060 committed one by one)", version)
	}

	logLockProbeDuration(t, store, waiting)

	movePastEveryPause(t, fake)
	err = testwait.Receive(t, "the runner to give up on 0061 after its last attempt", migrated)
	var lockTimeout *pgmigrate.LockTimeoutError
	if err == nil || !errors.As(err, &lockTimeout) || !strings.Contains(lockTimeout.Migration, "0061_messages_search_trigger") {
		t.Fatalf("the runner should have given up on 0061 at its lock timeout, got: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release messages: %v", err)
	}
	store.locking = pgmigrate.Locking{Clock: fake, Deadline: testDeadline(t)}
	go func() { migrated <- store.Migrate(ctx) }()
	if err := receiveMovingPastTheKeyPauses(t, store, fake, "migrate to return once the holder ended", migrated); err != nil {
		t.Fatalf("migrate once the holder ended: %v", err)
	}
	var version int
	if err := store.Pool.QueryRow(ctx, "select max(version) from schema_migrations").Scan(&version); err != nil {
		t.Fatalf("read version: %v", err)
	}
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	if last := migrations[len(migrations)-1].Version; version != last {
		t.Errorf("schema_migrations at %d after the holder ended, want %d, the highest migration", version, last)
	}
}
