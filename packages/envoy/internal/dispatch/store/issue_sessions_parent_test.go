package store

import (
	"context"
	"maps"
	"testing"
	"time"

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
				rendered, err = RowSecurityIssueSessionsSQL(RowSecurityClasses)
			} else {
				rendered, err = RowSecurityIssueSessionsDownSQL()
			}
			if err != nil {
				t.Fatal(err)
			}
			path := "migrations/20261229080225_issue_sessions_parent." + direction + ".sql"
			stored, err := migrationFiles.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(stored) != withoutKeyTriggers(path, rendered) {
				t.Fatalf("%s differs from the canonical issue-session maintenance builder", path)
			}
		})
	}
}

func TestIssueSessionsKnownParentRecomputeKeepsExactFirstTime(t *testing.T) {
	database := openStampedTestStore(t)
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
