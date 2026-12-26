package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func seedOwnerFill(t *testing.T, ctx context.Context) *Store {
	t.Helper()
	database := openMigratedTestStore(t, migrationBefore(t, issueSessionsTable))
	execFixture(t, ctx, database, "seed pre-trigger owner pairs", `
		insert into projects (key, name, default_assignee) values ('OWNERFILL', 'Owner fill', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('OWNERFILL-1', 'OWNERFILL', 1, 'First', '{"kind":"user","id":"alice"}', 'A'),
			('OWNERFILL-2', 'OWNERFILL', 2, 'Second', '{"kind":"user","id":"alice"}', 'B');
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('OWNERFILL-1', 1, 'comment.created', '{"kind":"session","id":"first"}', '{}', false, '2026-10-01 09:00:00+00'),
			('OWNERFILL-2', 1, 'comment.created', '{"kind":"session","id":"second"}', '{}', false, '2026-10-01 10:00:00+00');`)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return database
}

// TestTheIssueSessionsFillPassesTheEventsBeforeALockedIssue holds the second issue's owner lock. The fill commits the
// first issue's pair by halving its batch, then tries the locked issue alone, waiting longer after each try up to the
// longest pause, and ends once the lock is free.
func TestTheIssueSessionsFillPassesTheEventsBeforeALockedIssue(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := seedOwnerFill(t, ctx)
	fake := FakeClockForTest(database)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if err := LockOwners(ctx, writer, IssueOwner("OWNERFILL-2")); err != nil {
		t.Fatal(err)
	}
	fillCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_, err := database.FillIssueSessions(fillCtx)
		done <- err
	}()
	defer func() {
		cancel()
		<-stopped
	}()

	var pauses []time.Duration
	testwait.Until(t, "the fill to take its longest pause twice behind the locked issue", func() ([]time.Duration, bool) {
		select {
		case err := <-done:
			t.Fatalf("the fill returned %v while an issue it owes was locked", err)
		default:
		}
		if pause, armed := fillRetryPause(fake, true); armed {
			pauses = append(pauses, pause)
		}
		last := len(pauses) - 1
		return pauses, last > 0 && pauses[last] == issueSessionsFillLongestPause && pauses[last-1] == issueSessionsFillLongestPause
	})
	want := []time.Duration{issueSessionsFillFirstPause}
	for want[len(want)-1] < issueSessionsFillLongestPause {
		want = append(want, min(2*want[len(want)-1], issueSessionsFillLongestPause))
	}
	if got := slices.Compact(slices.Clone(pauses)); !slices.Equal(got, want) {
		t.Errorf("the fill's pauses were %v, each kept once; want %v", got, want)
	}
	first := issueSessionKey{issue: "OWNERFILL-1", session: "first"}
	second := issueSessionKey{issue: "OWNERFILL-2", session: "second"}
	requireSameIssueSessions(t, "the pairs before the locked issue", readIssueSessions(t, ctx, database), map[issueSessionKey]time.Time{
		first: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
	})

	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var filled error
	testwait.Until(t, "the fill to end once the issue is free, the test moving the store's clock past each pause", func() (bool, bool) {
		select {
		case filled = <-done:
			return true, true
		default:
		}
		_, armed := fillRetryPause(fake, true)
		return armed, false
	})
	if filled != nil {
		t.Fatalf("the fill after the lock was released: %v", filled)
	}
	requireSameIssueSessions(t, "every pair", readIssueSessions(t, ctx, database), map[issueSessionKey]time.Time{
		first:  time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
		second: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
	})
}

func TestIssueSessionsFillGivesWayToAHeldOwnerWithoutDelayingItsWrite(t *testing.T) {
	ctx := testwait.Context(t)
	database := seedOwnerFill(t, ctx)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if err := LockOwners(ctx, writer, IssueOwner("OWNERFILL-2")); err != nil {
		t.Fatal(err)
	}
	var writerPID int32
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		rows    int64
		outcome issueSessionsFillOutcome
		err     error
	}
	fillCtx, cancel := context.WithCancel(ctx)
	done := make(chan result, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		rows, outcome, err := database.tryFillIssueSessionsBatch(fillCtx, IssueSessionsFillBatch)
		done <- result{rows, outcome, err}
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	var got result
	testwait.Until(t, "the fill to give up without waiting for a held owner", func() (bool, bool) {
		select {
		case got = <-done:
			return true, true
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, writerPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting != 0 {
			t.Fatal("the fill waited for a held owner instead of giving up its table lock")
		}
		return false, false
	})
	if got.err != nil || got.rows != 0 || got.outcome != issueSessionsFillIssueHeld {
		t.Fatalf("held-owner batch = %+v, want no rows, no progress and a retry", got)
	}
	var issue *string
	var seq *int32
	if err := database.Pool.QueryRow(ctx, fillIssueSessionsCursorQuery).Scan(&issue, &seq); err != nil || issue != nil || seq != nil {
		t.Fatalf("held-owner batch cursor = (%v, %v), %v; want its original place", issue, seq, err)
	}
	if pairs := readIssueSessions(t, ctx, database); len(pairs) != 0 {
		t.Fatalf("held-owner batch committed pairs: %v", pairs)
	}
	if _, err := writer.Exec(ctx, `set local lock_timeout = '100ms';
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('OWNERFILL-2', 2, 'comment.created', '{"kind":"session","id":"second"}', '{}', false, '2026-10-01 08:00:00+00')`); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("the owner holder's event write was delayed by a failed fill batch: %v", err)
	}
	if _, err := database.FillIssueSessions(ctx); err != nil {
		t.Fatalf("retry after the owner holder committed: %v", err)
	}
	requireSameIssueSessions(t, "retried owner batch", readIssueSessions(t, ctx, database), map[issueSessionKey]time.Time{
		{issue: "OWNERFILL-1", session: "first"}:  time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
		{issue: "OWNERFILL-2", session: "second"}: time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC),
	})
}
