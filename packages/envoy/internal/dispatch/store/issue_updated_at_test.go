package store

import (
	"context"
	"testing"
)

// issueUpdatedAtVersion is the migration that creates issue_updated_at, its trigger and its fill.
const issueUpdatedAtVersion = 20261220171500

// issueUpdatedAtMismatches counts the issues whose row of issue_updated_at is missing or holds
// another updated_at, and the rows of issue_updated_at whose issue is gone.
func issueUpdatedAtMismatches(t *testing.T, ctx context.Context, s *Store) int {
	t.Helper()
	var n int
	if err := s.Pool.QueryRow(ctx, `
		select count(*)::int
		from issues i full join issue_updated_at u on u.key = i.key
		where i.key is null or u.key is null or u.updated_at <> i.updated_at`).Scan(&n); err != nil {
		t.Fatalf("compare issue_updated_at with issues: %v", err)
	}
	return n
}

// seedIssueUpdatedAtProjects writes the projects PA and PB, and in PA one issue for each key with
// its own updated_at.
func seedIssueUpdatedAtProjects(t *testing.T, ctx context.Context, s *Store, keys ...string) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		values ('PA', 'Project A', 'alice'), ('PB', 'Project B', 'alice')`); err != nil {
		t.Fatalf("seed projects: %v", err)
	}
	for n, key := range keys {
		if _, err := s.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank, updated_at)
			values ($1, 'PA', $2, $1, '{"kind":"user","id":"alice"}', $3, now() - make_interval(days => $2))`,
			key, n+1, "r"+key); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
	}
}

// TestTheIssueUpdatedAtTriggerKeepsOneRowAtEachIssuesUpdatedAt holds the trigger of
// 20261220171500 to its contract: an insert writes the issue's row; an update that changes neither
// updated_at nor key writes nothing; an update of updated_at moves the row with it; and a delete
// removes the row. After each step every issue has exactly its own row.
//
// No move of an issue to another project changes its key: issue_resolved, which a trigger fills
// for every issue, references issues (key) with no on update cascade, so the schema refuses the
// change. The trigger keeps one row through a key change all the same: with the issue's
// issue_resolved row deleted, the move leaves exactly one row, under the new key, at the issue's
// updated_at.
func TestTheIssueUpdatedAtTriggerKeepsOneRowAtEachIssuesUpdatedAt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, latestVersion)
	seedIssueUpdatedAtProjects(t, ctx, s, "PA-1", "PA-2")
	if n := issueUpdatedAtMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after two inserts %d issues or rows of issue_updated_at disagree", n)
	}

	rowVersion := func(key string) string {
		t.Helper()
		var xmin string
		if err := s.Pool.QueryRow(ctx, `select xmin::text from issue_updated_at where key = $1`, key).Scan(&xmin); err != nil {
			t.Fatalf("read the row of %s in issue_updated_at: %v", key, err)
		}
		return xmin
	}
	before := rowVersion("PA-1")
	if _, err := s.Pool.Exec(ctx, `update issues set title = 'retitled' where key = 'PA-1'`); err != nil {
		t.Fatalf("retitle PA-1: %v", err)
	}
	if after := rowVersion("PA-1"); after != before {
		t.Fatalf("an update that changes neither updated_at nor key rewrote the row of PA-1 (xmin %s, then %s)", before, after)
	}

	if _, err := s.Pool.Exec(ctx, `update issues set updated_at = updated_at + interval '1 hour' where key = 'PA-1'`); err != nil {
		t.Fatalf("move updated_at of PA-1: %v", err)
	}
	if n := issueUpdatedAtMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after an update of updated_at %d issues or rows of issue_updated_at disagree", n)
	}

	move := `update issues set key = 'PB-1', project_key = 'PB', number = 1, updated_at = now() where key = 'PA-2'`
	if _, err := s.Pool.Exec(ctx, move); !isSQLState(err, "23503") {
		t.Fatalf("move PA-2 to PB-1 while issue_resolved holds its row = %v, want the foreign key's refusal (SQLSTATE 23503)", err)
	}
	if _, err := s.Pool.Exec(ctx, `delete from issue_resolved where issue_key = 'PA-2'`); err != nil {
		t.Fatalf("delete the issue_resolved row of PA-2: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, move); err != nil {
		t.Fatalf("move PA-2 to PB-1: %v", err)
	}
	var rows int
	if err := s.Pool.QueryRow(ctx, `
		select count(*)::int from issue_updated_at where key in ('PA-2', 'PB-1')`).Scan(&rows); err != nil {
		t.Fatalf("read the moved issue's rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("the issue moved from PA-2 to PB-1 has %d rows in issue_updated_at, want 1", rows)
	}
	if n := issueUpdatedAtMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after the move %d issues or rows of issue_updated_at disagree", n)
	}

	if _, err := s.Pool.Exec(ctx, `delete from issues where key = 'PB-1'`); err != nil {
		t.Fatalf("delete PB-1: %v", err)
	}
	if n := issueUpdatedAtMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after a delete %d issues or rows of issue_updated_at disagree", n)
	}
}

// TestTheIssueUpdatedAtMigrationFillsEveryIssueStoredBeforeIt: issues written on a database
// migrated through the version before 20261220171500 each have their row, at their updated_at,
// once 20261220171500 applies.
func TestTheIssueUpdatedAtMigrationFillsEveryIssueStoredBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, issueUpdatedAtVersion-1)
	seedIssueUpdatedAtProjects(t, ctx, s, "PA-1", "PA-2", "PA-3")
	migrateThrough(t, s, issueUpdatedAtVersion)
	var rows int
	if err := s.Pool.QueryRow(ctx, `select count(*)::int from issue_updated_at`).Scan(&rows); err != nil {
		t.Fatalf("count issue_updated_at: %v", err)
	}
	if rows != 3 {
		t.Fatalf("issue_updated_at holds %d rows after the migration, want one for each of the 3 issues", rows)
	}
	if n := issueUpdatedAtMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after the migration %d issues or rows of issue_updated_at disagree", n)
	}
}
