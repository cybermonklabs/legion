package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestIssueSessionsParentMigrationMatchesCanonicalSources(t *testing.T) {
	for _, direction := range []string{"up", "down"} {
		t.Run(direction, func(t *testing.T) {
			var rendered string
			var err error
			if direction == "up" {
				rendered, err = RowSecurityIssueSessionsSQL(RowSecurityClasses)
			} else {
				rendered, err = RowSecurityIssueSessionsDownSQL()
			}
			if err != nil {
				t.Fatal(err)
			}
			path := "migrations/20261226000504_issue_sessions_parent." + direction + ".sql"
			stored, err := migrationFiles.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(stored) != rendered {
				t.Fatalf("%s differs from the canonical issue-session maintenance builder", path)
			}
		})
	}
}

func TestIssueSessionsDeferredMaintenanceAllowsActualIssueRemoval(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	ctx := t.Context()
	contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('KEYCASE-1', 1, 'comment.created', '{"kind":"session","id":"stored-pair"}', '{}', false, '2026-10-01 09:00:00+00')`)
	contentWant(t, database, `select count(*)::text from issue_sessions where issue_key = 'KEYCASE-1'`, "1")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			 values ('KEYCASE-1', 2, 'comment.created', '{"kind":"session","id":"deferred-pair"}', '{}', false, '2026-10-01 10:00:00+00')`,
			`delete from events where issue_key = 'KEYCASE-1'`,
			`delete from issues where key = 'KEYCASE-1'`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("commit stored and newly inserted event removal followed by actual issue removal: %v", err)
	}
	contentWant(t, database, `select count(*)::text from issues where key = 'KEYCASE-1'`, "0")
	contentWant(t, database, `select count(*)::text from events where issue_key = 'KEYCASE-1'`, "0")
	contentWant(t, database, `select count(*)::text from issue_sessions where issue_key = 'KEYCASE-1'`, "0")
	contentWant(t, database, `select count(*)::text from issues where key = 'KEYCASE-2'`, "1")
}

func TestIssueSessionsKnownParentRecomputeKeepsExactFirstTime(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	ctx := t.Context()
	contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
		('KEYCASE-1', 1, 'comment.created', '{"kind":"session","id":"exact-pair"}', '{}', false, '2026-10-01 09:00:00+00'),
		('KEYCASE-1', 2, 'comment.created', '{"kind":"session","id":"exact-pair"}', '{}', false, '2026-10-01 10:00:00+00'),
		('KEYCASE-2', 1, 'comment.created', '{"kind":"session","id":"other-pair"}', '{}', false, '2026-10-01 11:00:00+00')`)
	want := map[issueSessionKey]time.Time{
		{issue: "KEYCASE-1", session: "exact-pair"}: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
		{issue: "KEYCASE-2", session: "other-pair"}: time.Date(2026, 10, 1, 11, 0, 0, 0, time.UTC),
	}
	requireSameIssueSessions(t, "initial pairs", readIssueSessions(t, ctx, database), want)
	contentExec(t, database, `update events set created_at = '2026-10-01 12:00:00+00' where issue_key = 'KEYCASE-1' and seq = 1`)
	want[issueSessionKey{issue: "KEYCASE-1", session: "exact-pair"}] = time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	requireSameIssueSessions(t, "oldest event moved later", readIssueSessions(t, ctx, database), want)
	contentExec(t, database, `delete from events where issue_key = 'KEYCASE-1' and seq = 2`)
	want[issueSessionKey{issue: "KEYCASE-1", session: "exact-pair"}] = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	requireSameIssueSessions(t, "oldest remaining event deleted", readIssueSessions(t, ctx, database), want)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('KEYCASE-1', 3, 'comment.created', '{"kind":"session","id":"transient-pair"}', '{}', false, '2026-10-01 08:00:00+00');
			delete from events where issue_key = 'KEYCASE-1' and seq = 3`)
		return err
	}); err != nil {
		t.Fatalf("insert and delete an event while its issue remains: %v", err)
	}
	requireSameIssueSessions(t, "same-transaction insert and delete", readIssueSessions(t, ctx, database), want)
	contentExec(t, database, `delete from events where issue_key = 'KEYCASE-1'`)
	delete(want, issueSessionKey{issue: "KEYCASE-1", session: "exact-pair"})
	requireSameIssueSessions(t, "last event deleted", readIssueSessions(t, ctx, database), want)
}

func TestIssueSessionsRefuseNewMissingParentsAndKeepLegacyOrphansIncomplete(t *testing.T) {
	const before = 20261226000503
	database := openMigratedTestStore(t, before)
	ctx := t.Context()
	contentExec(t, database, `insert into issue_sessions (issue_key, session_id, first_at)
		values ('ABSENT-1', 'legacy-pair', '2026-10-01 09:00:00+00')`)
	if err := migrateOlderRows(t, ctx, database); err != nil {
		t.Fatalf("install issue-session parent protection: %v", err)
	}
	for _, statement := range []string{
		`insert into issue_sessions (issue_key, session_id, first_at) values ('ABSENT-2', 'new-pair', now())`,
		`insert into issue_sessions (issue_key, session_id, first_at, project_key) values ('ABSENT-2', 'forged-pair', now(), 'SEEDA')`,
		`update issue_sessions set issue_key = 'ABSENT-2' where issue_key = 'ABSENT-1'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
			t.Fatalf("missing-parent write %s returned %v, want SQLSTATE %s", statement, err, pgerrcode.ForeignKeyViolation)
		}
	}
	contentExec(t, database, `update issue_sessions set first_at = first_at + interval '1 minute' where issue_key = 'ABSENT-1'`)
	keyRows(t, database, RowSecurityClasses, "issue_sessions")
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "issue_sessions")
	if err != nil {
		t.Fatal(err)
	}
	var total, incomplete, unplaced int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where (`+metadata.Complete+`) is not true),
		count(*) filter (where expected.key_project_key is null)
		from issue_sessions t left join lateral (`+metadata.ExpectedKeys+`) expected on true`).Scan(&total, &incomplete, &unplaced); err != nil {
		t.Fatal(err)
	}
	if total != 1 || incomplete != 1 || unplaced != 1 {
		t.Fatalf("legacy orphan total/incomplete/unplaced = %d/%d/%d, want 1/1/1", total, incomplete, unplaced)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(ctx, tx, Viewer{Person: "carol", Sees: []string{"SEEDA"}}); err != nil {
			return err
		}
		var visible int
		if err := tx.QueryRow(ctx, `select count(*) from issue_sessions`).Scan(&visible); err != nil {
			return err
		}
		if visible != 0 {
			return fmt.Errorf("limited reader sees %d unresolved pairs", visible)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `select public.recompute_issue_session('ABSENT-2', 'new-pair')`); err != nil {
		t.Fatalf("recompute an absent issue without inserting a sentinel: %v", err)
	}
	contentWant(t, database, `select count(*)::text from issue_sessions`, "1")
}

func TestIssueSessionsFillReleasesItsTableLockForAnIssueDelete(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		ownerLocked  bool
	}{
		{name: "owner-locked delete", ownerLocked: true},
		{name: "delete"},
		{name: "change then delete", change: `update issues set title = 'Changed' where key = 'PARENTFILL-1'; `},
	} {
		t.Run(tc.name, func(t *testing.T) { requireFillYieldsToIssueDelete(t, tc.change, tc.ownerLocked) })
	}
}

func requireFillYieldsToIssueDelete(t *testing.T, change string, ownerLocked bool) {
	t.Helper()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, migrationBefore(t, issueSessionsTable))
	execFixture(t, ctx, database, "seed pre-trigger pairs", `
		insert into projects (key, name, default_assignee) values ('PARENTFILL', 'Parent fill', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PARENTFILL-1', 'PARENTFILL', 1, 'Deleted', '{"kind":"user","id":"alice"}', 'A'),
			('PARENTFILL-2', 'PARENTFILL', 2, 'Kept', '{"kind":"user","id":"alice"}', 'B');
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('PARENTFILL-1', 1, 'comment.created', '{"kind":"session","id":"deleted-pair"}', '{}', false, '2026-10-01 09:00:00+00'),
			('PARENTFILL-2', 1, 'comment.created', '{"kind":"session","id":"kept-pair"}', '{}', false, '2026-10-01 10:00:00+00');`)
	if err := migrateOlderRows(t, ctx, database); err != nil {
		t.Fatal(err)
	}
	deleter, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer deleter.Rollback(context.Background())
	if ownerLocked {
		if err := LockOwners(ctx, deleter, IssueOwner("PARENTFILL-1")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := deleter.Exec(ctx, change+`delete from events where issue_key = 'PARENTFILL-1'; delete from issues where key = 'PARENTFILL-1'`); err != nil {
		t.Fatalf("delete events and their issue before deferred maintenance: %v", err)
	}
	var deleterPID int32
	if err := deleter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&deleterPID); err != nil {
		t.Fatal(err)
	}
	fake := FakeClockForTest(database)
	fillCtx, cancel := context.WithCancel(ctx)
	type result struct {
		rows int64
		err  error
	}
	done := make(chan result, 1)
	var workers sync.WaitGroup
	workers.Go(func() {
		rows, err := database.FillIssueSessions(fillCtx)
		done <- result{rows: rows, err: err}
	})
	defer func() {
		cancel()
		workers.Wait()
	}()
	testwait.Until(t, "the fill to retry without waiting for the deleted issue", func() (bool, bool) {
		select {
		case got := <-done:
			t.Fatalf("fill returned before the issue delete committed: rows=%d err=%v", got.rows, got.err)
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, deleterPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting != 0 {
			if ownerLocked {
				t.Fatalf("%d fill backends wait on the owner-locked deleting issue while holding the pair table", waiting)
			}
			return true, true
		}
		paused := FillRetryPauseForTest(fake, false)
		return paused, paused
	})
	if err := deleter.Commit(ctx); err != nil {
		t.Fatalf("commit the issue delete while the fill has released its table lock: %v", err)
	}
	testwait.Until(t, "the fill's retry pause after the issue delete", func() (bool, bool) {
		paused := FillRetryPauseForTest(fake, true)
		return paused, paused
	})
	got := testwait.Receive(t, "the fill to finish after the issue delete", done)
	if got.err != nil || got.rows != 1 {
		t.Fatalf("retried fill = (%d, %v), want (1, nil)", got.rows, got.err)
	}
	requireSameIssueSessions(t, "after the delete and retried fill", readIssueSessions(t, ctx, database), map[issueSessionKey]time.Time{
		{issue: "PARENTFILL-2", session: "kept-pair"}: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
	})
	contentWant(t, database, `select count(*)::text from issue_sessions_fill`, "0")
}
