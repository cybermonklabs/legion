package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	issueResolvedAncestorsVersion     = 20261208100000
	issueResolvedAncestorsFillVersion = 20261208100001
)

var issueResolvedAncestorsMigrationFiles = []migrationLockSpec{
	{"20261208100000_issue_resolved_ancestors.up.sql", map[string][]string{"issue_resolved": {"AccessExclusiveLock"}},
		"set and alter table and create function", []string{"issue_resolved"}},
	{"20261208100001_issue_resolved_ancestors_fill.up.sql", map[string][]string{}, "", []string{"issue_resolved_ancestors_fill"}},
}

// TestIssueResolvedAncestorsMigrationsLockOnlyTheirOwnTables allows ACCESS EXCLUSIVE only for
// the nullable column's catalog write, under lock_timeout; the progress migration locks no
// existing table. Readers of the source tables can stay open through both migrations.
// Negative control: adding an update of issue_resolved to Migration A removes its catalog-only
// exemption and fails the 1-byte census; an ALTER of issues waits behind the held reader.
func TestIssueResolvedAncestorsMigrationsLockOnlyTheirOwnTables(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, issueResolvedAncestorsVersion, issueResolvedAncestorsFillVersion,
		issueResolvedAncestorsMigrationFiles, []string{"issues", "issue_components"})
}

// TestIssueResolvedAncestorsFillResumesItsCommittedCursorAndLogs seeds null ancestors, commits
// one keyset batch and stops, then runs the pass again. It must process only the remaining keys,
// finish its own record and leave IssueResolvedFill's record untouched. Null and [] stay distinct.
// Negative control: restarting at an empty cursor processes 12 rather than 8 issues; leaving
// ancestors out of the recompute's changed-row comparison leaves all 12 chains null.
func TestIssueResolvedAncestorsFillResumesItsCommittedCursorAndLogs(t *testing.T) {
	// Not parallel: it sets the fill's pace and records the default logger.
	ctx := context.Background()
	database := openTestStore(t)
	for _, sql := range []string{
		`insert into projects (key, name, default_assignee) values ('ARSM', 'Ancestry resume', 'alice')`,
		`insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		 select 'ARSM-' || lpad(n::text, 2, '0'), 'ARSM', n, 'Issue ' || n,
		        case when n > 1 then 'ARSM-' || lpad((n-1)::text, 2, '0') end,
		        '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		 from generate_series(1, 12) n`,
		`update issue_resolved set ancestors = null`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var original string
	if err := database.Pool.QueryRow(ctx, `select row_to_json(f)::text from issue_resolved_fill f`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	setCursorFillPace(t, &IssueResolvedAncestorsFill, 4, 0)
	processed, finished, err := IssueResolvedAncestorsFill.batch(ctx, database, 4)
	if err != nil || processed != 4 || finished {
		t.Fatalf("first batch = %d, %t, %v, want 4, false, nil", processed, finished, err)
	}
	var cursor string
	var known int
	if err := database.Pool.QueryRow(ctx, `select cursor, (select count(*) from issue_resolved where ancestors is not null) from issue_resolved_ancestors_fill`).Scan(&cursor, &known); err != nil {
		t.Fatal(err)
	}
	if cursor != "ARSM-04" || known != 4 {
		t.Fatalf("committed cursor = %q, known = %d, want ARSM-04, 4", cursor, known)
	}

	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	processed, err = database.FillIssueResolvedAncestors(ctx)
	if err != nil || processed != 8 {
		t.Fatalf("resumed fill = %d, %v, want 8, nil", processed, err)
	}
	began := oneLine(t, records, issueResolvedAncestorsFillBeganLine)
	if from := loggedAttr(t, began, "from_key").String(); from != "ARSM-04" {
		t.Errorf("from_key = %q, want ARSM-04", from)
	}
	if len(loggedLines(records, issueResolvedAncestorsFillFillingLine)) == 0 {
		t.Error("fill logged no progress")
	}
	oneLine(t, records, issueResolvedAncestorsFillFinishedLine)
	if done, err := database.IssueResolvedAncestorsFillDone(ctx); err != nil || !done {
		t.Fatalf("ancestry fill done = %t, %v", done, err)
	}
	var complete bool
	if err := database.Pool.QueryRow(ctx, `select completed_at is not null and cursor = 'ARSM-12' from issue_resolved_ancestors_fill`).Scan(&complete); err != nil || !complete {
		t.Fatalf("completion record = %t, %v", complete, err)
	}
	var root, last []string
	if err := database.Pool.QueryRow(ctx, `select ancestors from issue_resolved where issue_key = 'ARSM-01'`).Scan(&root); err != nil {
		t.Fatal(err)
	}
	if root == nil || len(root) != 0 {
		t.Fatalf("root ancestors = %#v, want known empty chain", root)
	}
	if err := database.Pool.QueryRow(ctx, `select ancestors from issue_resolved where issue_key = 'ARSM-12'`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(last, []string{"ARSM-11", "ARSM-10", "ARSM-09", "ARSM-08", "ARSM-07", "ARSM-06", "ARSM-05", "ARSM-04", "ARSM-03", "ARSM-02", "ARSM-01"}) {
		t.Fatalf("last ancestors = %v", last)
	}
	var after string
	if err := database.Pool.QueryRow(ctx, `select row_to_json(f)::text from issue_resolved_fill f`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != original {
		t.Fatalf("original fill record changed from %s to %s", original, after)
	}
	if n, err := database.FillIssueResolvedAncestors(ctx); err != nil || n != 0 {
		t.Fatalf("finished fill = %d, %v, want 0, nil", n, err)
	}
	oneLine(t, records, issueResolvedAncestorsFillNothingLine)
}
