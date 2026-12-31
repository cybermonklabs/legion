package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func beginTitlesWrite(t *testing.T, store *Store, what string) (pgx.Tx, int32) {
	t.Helper()
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var pid int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of %s: %v", what, err)
	}
	return tx, pid
}

func waitsForALock(t *testing.T, store *Store, pid int32) bool {
	t.Helper()
	var waits bool
	if err := store.Pool.QueryRow(context.Background(), `
		select exists(select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
		              where l.pid = $1 and not l.granted and a.datname = current_database())
	`, pid).Scan(&waits); err != nil {
		t.Fatalf("read whether backend %d waits for a lock: %v", pid, err)
	}
	return waits
}

func TestTwoTitledWritesOfOneSessionInOppositeLockOrdersBothCommit(t *testing.T) {
	t.Parallel()
	store := migratedTitlesStore(t)
	const lockedIssue, secondEventIssue = "TITLES-2", "TITLES-3"
	if _, err := store.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'TITLES', 2, 'Locked', '{"kind":"user","id":"alice"}', 'b'),
		       ($2, 'TITLES', 3, 'Second event', '{"kind":"user","id":"alice"}', 'c')
	`, lockedIssue, secondEventIssue); err != nil {
		t.Fatalf("seed %s, which the writes lock, and %s, which the second write's event is on: %v", lockedIssue, secondEventIssue, err)
	}
	const session = "ses_two_writes"
	firstAt := time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)
	first, firstPid := beginTitlesWrite(t, store, "the first write")
	second, secondPid := beginTitlesWrite(t, store, "the second write")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
	insertEvent := func(tx pgx.Tx, issue string, seq int, title string, at time.Time) error {
		_, err := tx.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, 'comment.created', $3::jsonb, '{}', false, $4)
		`, issue, seq, sessionActor(session, title), at)
		return err
	}
	lockIssue := func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select 1 from issues where key = $1 for update`, lockedIssue)
		return err
	}

	if err := insertEvent(first, titlesIssue, 1, "First write", firstAt); err != nil {
		t.Fatalf("the first write's event: %v", err)
	}
	if err := lockIssue(second); err != nil {
		t.Fatalf("the second write's lock of %s: %v", lockedIssue, err)
	}
	inserted := make(chan error, 1)
	running.Go(func() { inserted <- insertEvent(second, secondEventIssue, 1, "Second write", firstAt.Add(time.Minute)) })
	testwait.Until(t, "the second write's event to be stored or its backend to wait for a lock", func() (string, bool) {
		if len(inserted) == 1 || waitsForALock(t, store, secondPid) {
			return "", true
		}
		return fmt.Sprintf("backend %d waits for no lock and its insert has not returned", secondPid), false
	})
	locked := make(chan error, 1)
	running.Go(func() { locked <- lockIssue(first) })
	testwait.Until(t, "the first write's lock of "+lockedIssue+" to wait for a lock or to return", func() (string, bool) {
		if len(locked) == 1 || waitsForALock(t, store, firstPid) {
			return "", true
		}
		return fmt.Sprintf("backend %d waits for no lock and its lock has not returned", firstPid), false
	})
	if err := testwait.Receive(t, "the second write's event", inserted); err != nil {
		t.Fatalf("the second write's event: %v", err)
	}
	if err := second.Commit(ctx); err != nil {
		t.Fatalf("commit the second write: %v", err)
	}
	if err := testwait.Receive(t, "the first write's lock of "+lockedIssue, locked); err != nil {
		t.Fatalf("the first write's lock of %s: %v", lockedIssue, err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first write: %v", err)
	}

	old := eventsReadTitles(t, store)
	if old[session] != "Second write" {
		t.Fatalf("the old read names %s %q; want %q, the title of the later event", session, old[session], "Second write")
	}
	requireSameTitles(t, "session_titles, after both writes committed,", storedTitles(t, store), old)
}
