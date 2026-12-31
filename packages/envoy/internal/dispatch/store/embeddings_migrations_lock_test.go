package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEmbeddingsMigrationsLockOneTableAtATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 72)
	store.locking.RetryBudget = threeAttempts
	fake := underLocking(store, 0)
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, "update messages set id = id where false"); err != nil {
		t.Fatalf("hold messages: %v", err)
	}

	set := migrationsThrough(t, latestVersion)
	const messagesEmbeddings = "migrations/0077_messages_embeddings_trigger.up.sql"
	set[messagesEmbeddings].Data = append([]byte("lock table public.issues in access exclusive mode;\n"), set[messagesEmbeddings].Data...)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	migrated := make(chan error, 1)
	go func() { migrated <- store.MigrateSet(runCtx, set) }()

	if waiting := runnerHoldsWhileItWaits(t, store, "messages", "ShareRowExclusiveLock", "issues"); waiting.Holds {
		t.Fatalf("while the runner (pid %d) waited for messages, it held issues' ACCESS EXCLUSIVE lock, which a read of issues waits behind", waiting.PID)
	}
	if version := readWhileTheRunnerWaits(t, store, "issues"); version != 76 {
		t.Errorf("while the runner waited for messages, schema_migrations was at %d, want 76 (0073-0076 committed one by one)", version)
	}

	movePastEveryPause(t, fake)
	err = testwait.Receive(t, "the runner to give up on 0077 after its last attempt", migrated)
	var lockTimeout *pgmigrate.LockTimeoutError
	if err == nil || !errors.As(err, &lockTimeout) || !strings.Contains(lockTimeout.Migration, "0077_messages_embeddings_trigger") {
		t.Fatalf("the runner should have given up on 0077 at its lock timeout, got: %v", err)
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
