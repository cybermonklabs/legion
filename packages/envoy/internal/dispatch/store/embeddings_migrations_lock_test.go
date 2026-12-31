package store

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEmbeddingsMigrationsLockOneTableAtATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 72)
	store.locking.RetryBudget = threeAttempts
	fake := underLocking(store, 2*time.Second)
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, "update messages set id = id where false"); err != nil {
		t.Fatalf("hold messages: %v", err)
	}

	migrated := make(chan error, 1)
	go func() { migrated <- store.Migrate(ctx) }()

	waiting := runnerHoldsWhileItWaits(t, store, "messages", "ShareRowExclusiveLock", "issues")
	if waiting.Holds {
		t.Fatalf("while the runner (pid %d) waited for messages, it held issues' ACCESS EXCLUSIVE lock, which a read of issues waits behind", waiting.PID)
	}
	if version := readWhileTheRunnerWaits(t, store, "issues"); version != 76 {
		t.Errorf("while the runner waited for messages, schema_migrations was at %d, want 76 (0073-0076 committed one by one)", version)
	}

	logLockProbeDuration(t, store, waiting)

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
	replayStarted := time.Now()
	go func() { migrated <- store.Migrate(ctx) }()
	if err := receiveMovingPastTheKeyPauses(t, store, fake, "migrate to return once the holder ended", migrated); err != nil {
		t.Fatalf("migrate once the holder ended: %v", err)
	}
	t.Logf("store lock phase post-release replay: %s", time.Since(replayStarted))
	var version int
	ledgerStarted := time.Now()
	if err := store.Pool.QueryRow(ctx, "select max(version) from schema_migrations").Scan(&version); err != nil {
		t.Fatalf("read version: %v", err)
	}
	t.Logf("store lock phase ledger query: %s", time.Since(ledgerStarted))
	loadStarted := time.Now()
	migrations, err := loadEmbeddingsMigrationsWithProfile(t)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	t.Logf("store lock phase migration file load: %s", time.Since(loadStarted))
	if last := migrations[len(migrations)-1].Version; version != last {
		t.Errorf("schema_migrations at %d after the holder ended, want %d, the highest migration", version, last)
	}
}

func loadEmbeddingsMigrationsWithProfile(t *testing.T) ([]pgmigrate.Migration, error) {
	t.Helper()
	if flag.Lookup("test.run").Value.String() != "^TestEmbeddingsMigrationsLockOneTableAtATime$" {
		return pgmigrate.Load(migrationFiles, "migrations")
	}
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		t.Fatal("TEST_UNDECLARED_OUTPUTS_DIR is empty")
	}
	file, err := os.Create(filepath.Join(dir, "embeddings-migration-load.pprof"))
	if err != nil {
		t.Fatalf("create full migration load profile: %v", err)
	}
	if err := pprof.StartCPUProfile(file); err != nil {
		file.Close()
		t.Fatalf("start full migration load profile: %v", err)
	}
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	pprof.StopCPUProfile()
	if closeErr := file.Close(); closeErr != nil {
		t.Fatalf("close full migration load profile: %v", closeErr)
	}
	return migrations, err
}
