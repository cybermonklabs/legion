package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The two migrations of block_refs' index of targets: blockRefsSourceIndex builds
// block_refs_to_source on (to_kind, to_id, ((artifact_id)::text)), and dropBlockRefsTargetIndex
// drops block_refs_to on (to_kind, to_id), the index it replaces. beforeBlockRefsSourceIndex is a
// version before them, not the one just before: main's 20261120021308_search_text_versions sits
// between it and blockRefsSourceIndex, so a census from it reads that migration too, and each test
// reads only the entry of the migration it names.
const (
	beforeBlockRefsSourceIndex = 20261118020802
	blockRefsSourceIndex       = 20261120222732
	dropBlockRefsTargetIndex   = 20261120222733
)

// blockRefsReaderHold is how long TestTheBlockRefsTargetIndexDropWaitsOutAReaderPastTheRunnersAttempts
// holds its reader of block_refs open.
const blockRefsReaderHold = 30 * time.Second

// The drop of block_refs_to waits out a reader of block_refs that outlasts pgmigrate.LockTimeout
// (5 s) and runnerGivesUpAfter (21 s) in one continuous wait. drop index takes ACCESS EXCLUSIVE on
// block_refs, which waits for every reader, and a read an earlier pod left can still run when the
// boot's drop asks for that lock. The migration sets its own set local lock_timeout of 120 s; the
// Store migrates under production's zero pgmigrate.Locking (pgmigrate.LockTimeoutRetryBudget,
// three minutes, which no attempt of the run has spent before the drop), so the cut of the drop's
// attempt does not end the 30 s wait, and the test holds that the same backend is still waiting on
// the same statement (pg_stat_activity's pid and query_start) at the end of the 30 s hold as at
// its start, so no 5 s lock_timeout ended and retried it.
//
// The reader holds ACCESS SHARE on block_refs for 30 s, on a connection of its own, past
// runnerGivesUpAfter (21 s). Migrate runs on context.Background(), as the boot runs it on a
// context with no deadline. A deadline in the runner shorter than 30 s would end the wait and fail
// this test through Migrate's error. The test does not hold the reader for the drop's whole 120 s:
// that nothing ends the wait between 30 s and 120 s is read from the code. The boot's context is
// the one main (cmd/dispatch/main.go) makes with signal.NotifyContext, which carries no deadline,
// and main hands it to database.Migrate(ctx) with none added. Migrate and migrate (store.go) add
// none. The one context.WithTimeout in store.go, closeBounded's, bounds only the close of a
// connection. pgmigrate's cut of the drop's first attempt falls LockTimeoutRetryBudget (3 min)
// after it began, past the drop's 120 s, since no attempt before it timed out to spend the
// budget, and its other bounds cover only a diagnosis of the holders after a lock timeout
// (diagnoseHolders) and its cleanup, the lock watch's cancel reading and close, and the restore of
// a non-transactional migration's session settings, which the drop, a transactional migration,
// does not run.
func TestTheBlockRefsTargetIndexDropWaitsOutAReaderPastTheRunnersAttempts(t *testing.T) {
	t.Parallel()
	if blockRefsReaderHold <= runnerGivesUpAfter {
		t.Fatalf("the reader's hold of %s does not outlast %s", blockRefsReaderHold, runnerGivesUpAfter)
	}
	ctx := context.Background()
	store := openMigratedTestStore(t, blockRefsSourceIndex)
	reader, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the reader: %v", err)
	}
	t.Cleanup(func() { reader.Close(context.Background()) })
	read, err := reader.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reader's transaction: %v", err)
	}
	if _, err := read.Exec(ctx, "select 1 from block_refs limit 1"); err != nil {
		t.Fatalf("read block_refs: %v", err)
	}

	var migrateErr error
	var returned time.Time
	migrated := make(chan struct{})
	go func() {
		defer close(migrated)
		migrateErr = store.Migrate(context.Background())
		returned = time.Now()
	}()
	// Clean up in LIFO order: roll back the reader first so Migrate unblocks on an early failure,
	// then wait for Migrate to return before closing the reader connection and tearing down.
	t.Cleanup(func() { <-migrated })
	t.Cleanup(func() { _ = read.Rollback(context.Background()) })

	type waiting struct {
		pid   int32
		start time.Time
	}
	readerPID := int32(reader.PgConn().PID())
	const blockedByReader = `select pid, query_start from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`
	first := testwait.Until(t, "the drop of block_refs_to to wait behind the reader", func() (waiting, bool) {
		select {
		case <-migrated:
			t.Fatalf("store.Migrate returned before the drop waited behind the reader: %v", migrateErr)
		default:
		}
		var w waiting
		if err := store.Pool.QueryRow(ctx, blockedByReader, readerPID).Scan(&w.pid, &w.start); err != nil {
			return waiting{}, false
		}
		return w, true
	})
	held := time.Now()
	time.Sleep(blockRefsReaderHold)
	select {
	case <-migrated:
		t.Fatalf("store.Migrate returned while the reader held block_refs for %s: %v", blockRefsReaderHold, migrateErr)
	default:
	}
	var end waiting
	if err := store.Pool.QueryRow(ctx, blockedByReader, readerPID).Scan(&end.pid, &end.start); err != nil {
		t.Fatalf("after %s the drop was no longer waiting behind the reader (%v): a shorter lock_timeout ended its wait", blockRefsReaderHold, err)
	}
	if end.pid != first.pid || !end.start.Equal(first.start) {
		t.Fatalf("after %s the waiter changed from pid %d started %s to pid %d started %s: the drop timed out and retried instead of waiting in one statement",
			blockRefsReaderHold, first.pid, first.start, end.pid, end.start)
	}
	commitSent := time.Now()
	if err := read.Commit(ctx); err != nil {
		t.Fatalf("commit the reader: %v", err)
	}
	testwait.Receive(t, "store.Migrate to finish once the reader committed", migrated)
	if migrateErr != nil {
		t.Fatalf("store.Migrate with a reader of block_refs held for %s: %v", blockRefsReaderHold, migrateErr)
	}
	if returned.Before(commitSent) {
		t.Errorf("store.Migrate returned %s after the drop queued, before the reader committed at %s: the drop did not wait for the reader", returned.Sub(held), commitSent.Sub(held))
	}
	assertDatabaseObjectsAbsent(t, ctx, store.Pool, "select indexname from pg_indexes where schemaname = current_schema()", []string{"block_refs_to"})
	var recorded bool
	if err := store.Pool.QueryRow(ctx, "select exists (select from schema_migrations where version = $1)", dropBlockRefsTargetIndex).Scan(&recorded); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if !recorded {
		t.Errorf("schema_migrations does not record %d, the drop's version", dropBlockRefsTargetIndex)
	}
}
