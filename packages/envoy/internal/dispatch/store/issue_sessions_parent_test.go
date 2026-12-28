package store

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

type issueSessionKey struct {
	issue, session string
}

func readIssueSessions(t *testing.T, ctx context.Context, database *Store) map[issueSessionKey]time.Time {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select issue_key, session_id, first_at from issue_sessions`)
	if err != nil {
		t.Fatalf("read issue_sessions: %v", err)
	}
	pairs := map[issueSessionKey]time.Time{}
	var key issueSessionKey
	var firstAt time.Time
	if _, err := pgx.ForEachRow(rows, []any{&key.issue, &key.session, &firstAt}, func() error {
		pairs[key] = firstAt
		return nil
	}); err != nil {
		t.Fatalf("read issue_sessions: %v", err)
	}
	return pairs
}

func requireSameIssueSessions(t *testing.T, what string, got, want map[issueSessionKey]time.Time) {
	t.Helper()
	if !maps.EqualFunc(got, want, time.Time.Equal) {
		t.Fatalf("%s: got pairs %v, want %v", what, got, want)
	}
}

func TestIssueSessionsParentMigrationMatchesCanonicalSources(t *testing.T) {
	for _, direction := range []string{"up", "down"} {
		t.Run(direction, func(t *testing.T) {
			var rendered string
			var err error
			if direction == "up" {
				rendered, err = RowSecurityIssueSessionsSQL(contentFinalRegistry())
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
	if err := database.Migrate(ctx); err != nil {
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
