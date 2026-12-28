package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const dropBlockRefsTargetIndex = 20261120222733

const blockRefsDropBound = 120 * time.Second

const blockRefsReaderHold = 22 * time.Second

type blockRefsDropWait struct {
	PID    uint32
	Since  *time.Time
	Waited time.Duration
}

func TestTheBlockRefsTargetIndexDropWaitsOutAReaderPastTheRunnersAttempts(t *testing.T) {
	t.Parallel()
	if shortLockTimeout >= blockRefsDropBound {
		t.Fatalf("the runner's lock_timeout of %s does not end before the drop's own %s, so a drop with no bound of its own would pass", shortLockTimeout, blockRefsDropBound)
	}
	if blockRefsReaderHold <= runnerGivesUpAfter {
		t.Fatalf("the reader commits once the drop has waited %s, which does not outlast %s, what three of the runner's attempts at production's lock_timeout and the pauses between them take, so a bound of that length on the drop's wait would pass", blockRefsReaderHold, runnerGivesUpAfter)
	}
	if blockRefsReaderHold >= blockRefsDropBound {
		t.Fatalf("the reader commits once the drop has waited %s, which the drop's own lock_timeout of %s does not outlast, so that lock_timeout would end the wait and fail a drop that is right", blockRefsReaderHold, blockRefsDropBound)
	}
	ctx := t.Context()
	store := openEmptyTestStore(t)
	if _, err := store.Pool.Exec(ctx, `
		create table block_refs (artifact_id uuid not null, to_kind text not null, to_id text not null);
		create index block_refs_to on block_refs (to_kind, to_id);
		create index block_refs_to_source on block_refs (to_kind, to_id, ((artifact_id)::text));
	`); err != nil {
		t.Fatalf("create the block_refs indexes: %v", err)
	}
	name := fmt.Sprintf("migrations/%d_drop_block_refs_to.up.sql", dropBlockRefsTargetIndex)
	sql, err := migrationFiles.ReadFile(name)
	if err != nil {
		t.Fatalf("read the shipped index drop: %v", err)
	}
	set := fstest.MapFS{name: {Data: sql}}
	fake := underLocking(store, shortLockTimeout)
	reader, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the reader: %v", err)
	}
	t.Cleanup(func() { reader.Close(context.Background()) })
	read, err := reader.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reader's transaction: %v", err)
	}
	t.Cleanup(func() { _ = read.Rollback(context.Background()) })
	if _, err := read.Exec(ctx, "select 1 from block_refs limit 1"); err != nil {
		t.Fatalf("read block_refs: %v", err)
	}

	migrated := make(chan error, 1)
	go func() { migrated <- store.MigrateSet(ctx, set) }()
	pausing := func(now time.Time, pending []time.Time) bool {
		return slices.ContainsFunc(pending, now.Add(retryPause(1)).Equal)
	}
	dropWait := func() (blockRefsDropWait, bool) {
		var wait blockRefsDropWait
		err := store.Pool.QueryRow(ctx, `select pid, waitstart, coalesce(clock_timestamp() - waitstart, interval '0') from pg_locks
			where relation = 'block_refs'::regclass and mode = 'AccessExclusiveLock' and not granted
				and database = (select oid from pg_database where datname = current_database())
				and pid in (`+runnerBackend+`)`, migrationLockKey).Scan(&wait.PID, &wait.Since, &wait.Waited)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return wait, false
		case err != nil:
			t.Fatalf("read the drop's wait for block_refs: %v", err)
		}
		return wait, true
	}
	waited := testwait.UntilBeforeAnswer(t, "the drop of block_refs_to to wait for block_refs past the runner's lock_timeout", "store.MigrateSet", migrated, func() (blockRefsDropWait, bool) {
		if pausing(fake.Now(), fake.Armed()) {
			t.Fatalf("the runner armed its pause after an attempt that gave up at its own lock_timeout of %s: the drop waited for the reader under the runner's bound, not its own", shortLockTimeout)
		}
		wait, _ := dropWait()
		return wait, wait.Waited > shortLockTimeout
	})
	if armed, moved := fake.SetWhen(func(now time.Time, pending []time.Time) (time.Time, bool) {
		return now.Add(blockRefsDropBound), !pausing(now, pending)
	}); !moved {
		t.Fatalf("the runner armed its pause after an attempt that gave up at its own lock_timeout of %s (armed: %v): the drop waited for the reader under the runner's bound, not its own", shortLockTimeout, armed)
	}
	last := waited
	held := testwait.Until(t, fmt.Sprintf("the drop of block_refs_to to wait %s for block_refs, on the database's clock", blockRefsReaderHold), func() (blockRefsDropWait, bool) {
		wait, found := dropWait()
		same := found && wait.PID == waited.PID && wait.Since != nil && wait.Since.Equal(*waited.Since)
		if same {
			last = wait
		}
		select {
		case err := <-migrated:
			t.Fatalf("store.MigrateSet returned %v while the reader still held block_refs, when the drop (pid %d) had waited %s for it at the last reading, short of %s: something ended the drop's wait", err, last.PID, last.Waited, blockRefsReaderHold)
		default:
		}
		if pausing(fake.Now(), fake.Armed()) {
			t.Fatalf("the runner armed its pause after an attempt that gave up, when the drop (pid %d) had waited %s for block_refs at the last reading: a lock_timeout shorter than %s ended the drop's wait", last.PID, last.Waited, blockRefsReaderHold)
		}
		switch {
		case !found:
			t.Fatalf("the drop's wait for block_refs (pid %d) is gone from pg_locks while the reader still holds block_refs, after the drop had waited %s at the last reading, short of %s: something ended the drop's wait", last.PID, last.Waited, blockRefsReaderHold)
		case !same:
			t.Fatalf("pg_locks shows a wait for block_refs by pid %d that began at %v, not the drop's wait (pid %d, begun at %v), which had waited %s at the last reading, short of %s: something ended the drop's wait and another began", wait.PID, wait.Since, waited.PID, waited.Since, last.Waited, blockRefsReaderHold)
		}
		return wait, wait.Waited >= blockRefsReaderHold
	})
	select {
	case err := <-migrated:
		t.Fatalf("store.MigrateSet returned %v while the reader still held block_refs, after the drop (pid %d) had waited %s for it: the drop did not wait for the reader", err, held.PID, held.Waited)
	default:
	}
	if err := read.Commit(ctx); err != nil {
		t.Fatalf("commit the reader: %v", err)
	}
	if err := receiveMovingPastTheKeyPauses(t, store, fake, "store.MigrateSet to return once the reader committed", migrated); err != nil {
		t.Fatalf("store.MigrateSet with a reader of block_refs held until the drop had waited %s, past the runner's lock_timeout of %s, while its clock passed the drop's own %s: %v", held.Waited, shortLockTimeout, blockRefsDropBound, err)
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
