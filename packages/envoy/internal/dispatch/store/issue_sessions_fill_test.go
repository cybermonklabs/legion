package store

import (
	"context"
	"testing"
	"time"
)

type issueSessionKey struct {
	issue   string
	session string
}

// readIssueSessions reads every row of issue_sessions into a map keyed by (issue_key, session_id).
func readIssueSessions(t *testing.T, ctx context.Context, s *Store) map[issueSessionKey]time.Time {
	t.Helper()
	rows, err := s.Pool.Query(ctx, `select issue_key, session_id, first_at from issue_sessions`)
	if err != nil {
		t.Fatalf("read issue_sessions: %v", err)
	}
	defer rows.Close()
	got := map[issueSessionKey]time.Time{}
	for rows.Next() {
		var key issueSessionKey
		var firstAt time.Time
		if err := rows.Scan(&key.issue, &key.session, &firstAt); err != nil {
			t.Fatalf("scan issue_sessions row: %v", err)
		}
		got[key] = firstAt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate issue_sessions: %v", err)
	}
	return got
}

// readMainIssueSessions reads main's group-by answer directly from events under main's sessionWrote
// predicate (legion/phase_work.go:108).
func readMainIssueSessions(t *testing.T, ctx context.Context, s *Store) map[issueSessionKey]time.Time {
	t.Helper()
	rows, err := s.Pool.Query(ctx, `
		select issue_key, actor->>'id', min(created_at)
		  from events
		 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
		 group by 1, 2
	`)
	if err != nil {
		t.Fatalf("read main issue_sessions from events: %v", err)
	}
	defer rows.Close()
	want := map[issueSessionKey]time.Time{}
	for rows.Next() {
		var key issueSessionKey
		var firstAt time.Time
		if err := rows.Scan(&key.issue, &key.session, &firstAt); err != nil {
			t.Fatalf("scan main issue_sessions row: %v", err)
		}
		want[key] = firstAt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate main issue_sessions: %v", err)
	}
	return want
}

func requireSameIssueSessions(t *testing.T, what string, got, want map[issueSessionKey]time.Time) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d pairs %v, want %d pairs %v", what, len(got), got, len(want), want)
	}
	for k, wantAt := range want {
		gotAt, ok := got[k]
		if !ok {
			t.Fatalf("%s: missing pair %+v (want %s)", what, k, wantAt)
		}
		if !gotAt.Equal(wantAt) {
			t.Fatalf("%s: pair %+v first_at = %s, want %s", what, k, gotAt, wantAt)
		}
	}
}

// TestTheFillResumesAndFinishesOnce seeds pre-trigger events on a database migrated through the
// version before the issue_sessions migrations, migrates to head, stops the fill after its first
// batch, checks the persisted cursor, resumes with FillIssueSessions to completion, verifies
// issue_sessions equals main's group by over events, and verifies a second run finds no progress
// row and writes nothing.
func TestTheFillResumesAndFinishesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, migrationBefore(t, issueSessionsTable))

	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('FILL', 'Fill', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	for i, key := range []string{"FILL-1", "FILL-2", "FILL-3"} {
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'FILL', $2, $1, '{"kind":"user","id":"alice"}', $3)
		`, key, i+1, key); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
	}

	base := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	at := func(mins int) time.Time { return base.Add(time.Duration(mins) * time.Minute) }

	// Seed pre-trigger events spanning several issues and batches (at batch size 3):
	//   - FILL-1 seq 1..4: batch 1 takes (FILL-1, 1..3); (FILL-1, 4) falls in batch 2 and carries an
	//     earlier created_at for ses_a than seq 1, exercising the upsert guard across batches.
	//   - FILL-2 seq 1..3: all non-session events, so a batch that writes 0 rows still advances.
	//   - FILL-3 seq 1..3: session with empty id '', session with missing id (ignored), normal session.
	//   - One project event with null issue_key (ignored by the fill).
	type seedEvent struct {
		issueKey   *string
		projectKey *string
		seq        int
		actor      string
		createdAt  time.Time
	}
	str := func(v string) *string { return &v }
	events := []seedEvent{
		{issueKey: str("FILL-1"), seq: 1, actor: `{"kind":"session","id":"ses_a"}`, createdAt: at(30)},
		{issueKey: str("FILL-1"), seq: 2, actor: `{"kind":"session","id":"ses_b"}`, createdAt: at(20)},
		{issueKey: str("FILL-1"), seq: 3, actor: `{"kind":"user","id":"alice"}`, createdAt: at(10)},
		{issueKey: str("FILL-1"), seq: 4, actor: `{"kind":"session","id":"ses_a"}`, createdAt: at(15)},
		{issueKey: str("FILL-2"), seq: 1, actor: `{"kind":"user","id":"alice"}`, createdAt: at(40)},
		{issueKey: str("FILL-2"), seq: 2, actor: `{"kind":"user","id":"bob"}`, createdAt: at(41)},
		{issueKey: str("FILL-2"), seq: 3, actor: `{"kind":"user","id":"carol"}`, createdAt: at(42)},
		{issueKey: str("FILL-3"), seq: 1, actor: `{"kind":"session","id":""}`, createdAt: at(50)},
		{issueKey: str("FILL-3"), seq: 2, actor: `{"kind":"session"}`, createdAt: at(51)},
		{issueKey: str("FILL-3"), seq: 3, actor: `{"kind":"session","id":"ses_c"}`, createdAt: at(52)},
		{projectKey: str("FILL"), seq: 1, actor: `{"kind":"session","id":"ses_proj"}`, createdAt: at(5)},
	}
	for i, ev := range events {
		if _, err := database.Pool.Exec(ctx, `
			insert into events (issue_key, project_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, $3, 'comment.created', $4::jsonb, '{}', false, $5)
		`, ev.issueKey, ev.projectKey, ev.seq, ev.actor, ev.createdAt); err != nil {
			t.Fatalf("seed event %d: %v", i, err)
		}
	}

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate to head: %v", err)
	}

	// Before the fill, issue_sessions is empty and issue_sessions_fill holds one unstarted row.
	if got := readIssueSessions(t, ctx, database); len(got) != 0 {
		t.Fatalf("issue_sessions before fill = %v, want empty", got)
	}
	var cursorIssue *string
	var cursorSeq *int32
	if err := database.Pool.QueryRow(ctx, `select issue_key, seq from issue_sessions_fill`).Scan(&cursorIssue, &cursorSeq); err != nil {
		t.Fatalf("read initial progress row: %v", err)
	}
	if cursorIssue != nil || cursorSeq != nil {
		t.Fatalf("initial cursor = (%v, %v), want (nil, nil)", cursorIssue, cursorSeq)
	}

	database.IssueSessionsFillRows = 3

	// Stop after the first batch by running one batch directly and observing the persisted cursor.
	firstRows, firstFinished, _, err := database.fillIssueSessionsBatch(ctx, database.IssueSessionsFillRows)
	if err != nil {
		t.Fatalf("first fill batch: %v", err)
	}
	if firstFinished {
		t.Fatal("first fill batch finished unexpectedly with more events remaining")
	}
	if firstRows != 2 {
		t.Fatalf("first fill batch wrote %d rows, want 2 (ses_a and ses_b on FILL-1)", firstRows)
	}
	if err := database.Pool.QueryRow(ctx, `select issue_key, seq from issue_sessions_fill`).Scan(&cursorIssue, &cursorSeq); err != nil {
		t.Fatalf("read cursor after first batch: %v", err)
	}
	if cursorIssue == nil || *cursorIssue != "FILL-1" || cursorSeq == nil || *cursorSeq != 3 {
		t.Fatalf("cursor after first batch = (%v, %v), want (FILL-1, 3)", cursorIssue, cursorSeq)
	}
	partial := readIssueSessions(t, ctx, database)
	if got := partial[issueSessionKey{"FILL-1", "ses_a"}]; !got.Equal(at(30)) {
		t.Fatalf("after batch 1, (FILL-1, ses_a) first_at = %s, want %s before batch 2 lowers it", got, at(30))
	}

	// Resume from the persisted cursor and finish the fill.
	resumedRows, err := database.FillIssueSessions(ctx)
	if err != nil {
		t.Fatalf("resume FillIssueSessions: %v", err)
	}
	// Batch 2 lowers (FILL-1, ses_a) to at(15) (1 row), batch 3 reads FILL-2/FILL-3 (1 row: ses '' on FILL-3),
	// batch 4 reads remaining FILL-3 (1 row: ses_c on FILL-3) -> 3 rows written after batch 1.
	if resumedRows != 3 {
		t.Fatalf("resumed FillIssueSessions wrote %d rows, want 3", resumedRows)
	}

	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_sessions_fill`).Scan(&owed); err != nil {
		t.Fatalf("count progress rows after fill: %v", err)
	}
	if owed != 0 {
		t.Fatalf("issue_sessions_fill holds %d rows after fill, want 0", owed)
	}

	want := readMainIssueSessions(t, ctx, database)
	if len(want) != 4 {
		t.Fatalf("main group-by expected 4 pairs, got %d: %v", len(want), want)
	}
	requireSameIssueSessions(t, "issue_sessions after resumed fill", readIssueSessions(t, ctx, database), want)

	// A second run finds no progress row and writes nothing.
	again, err := database.FillIssueSessions(ctx)
	if err != nil {
		t.Fatalf("second FillIssueSessions: %v", err)
	}
	if again != 0 {
		t.Fatalf("second FillIssueSessions wrote %d rows, want 0", again)
	}
	requireSameIssueSessions(t, "issue_sessions after second fill", readIssueSessions(t, ctx, database), want)
}
