package store

import (
	"context"
	"testing"
)

// pullRequestHeadsAttributionCompleteVersion is the migration that adds
// pull_request_heads.attribution_complete: whether the issue a row credits was read from every
// attribution source the pull request has.
const pullRequestHeadsAttributionCompleteVersion = 20261209140658

// TestEveryExistingPullRequestHeadReadsItsAttributionComplete: every row stored before the
// migration, credited to an issue or to nobody, read or unread, open or merged, reads
// attribution_complete true after it, with its issue and its read time as they were, since no
// stored fact says which of them an incomplete write left. The census answers 0, and the column is
// a boolean, not null, whose default is true. The release before's statements name no
// attribution_complete: its insert stores a row that reads true, and its update of a row leaves the
// column as it stands, false included.
func TestEveryExistingPullRequestHeadReadsItsAttributionComplete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, pullRequestHeadsAttributionCompleteVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('ACME-1', 'ACME', 1, 'The work', '{"kind":"user","id":"alice"}', 'U');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, attribution_source, event_at, checked_at)
		values
			('acme/widgets', 1, 'aaaa', 'open', 'ACME-1', 'title_body', now(), now()),
			('acme/widgets', 2, 'bbbb', 'open', null, 'none', now(), null),
			('acme/widgets', 3, 'cccc', 'merged', 'ACME-1', 'branch', now(), now());
	`); err != nil {
		t.Fatalf("store head rows before the migration: %v", err)
	}
	if got := censusCount(t, store, pullRequestHeadsAttributionCompleteVersion); got != 0 {
		t.Fatalf("census = %d, want 0: the migration refuses no row", got)
	}
	if err := store.migrate(ctx, migrationsThrough(t, pullRequestHeadsAttributionCompleteVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", pullRequestHeadsAttributionCompleteVersion, err)
	}

	type row struct {
		complete, checked bool
		issue             *string
	}
	read := func(number int) row {
		t.Helper()
		var got row
		if err := store.Pool.QueryRow(ctx, `
			select attribution_complete, checked_at is not null, issue_key
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&got.complete, &got.checked, &got.issue); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		return got
	}
	for _, kase := range []struct {
		number  int
		why     string
		issue   string
		checked bool
	}{
		{1, "an open row credited to an issue and read", "ACME-1", true},
		{2, "an open row credited to nobody and unread", "", false},
		{3, "a merged row credited to an issue and read", "ACME-1", true},
	} {
		got := read(kase.number)
		issue := ""
		if got.issue != nil {
			issue = *got.issue
		}
		if !got.complete || issue != kase.issue || got.checked != kase.checked {
			t.Errorf("#%d, %s, after the migration: complete %v, issue %q, checked %v; want complete, issue %q, checked %v",
				kase.number, kase.why, got.complete, issue, got.checked, kase.issue, kase.checked)
		}
	}

	// column_default is null for a column with no default, read here as the empty string.
	var dataType, isNullable, columnDefault string
	if err := store.Pool.QueryRow(ctx, `
		select data_type, is_nullable, coalesce(column_default, '')
		from information_schema.columns
		where table_schema = 'public' and table_name = 'pull_request_heads' and column_name = 'attribution_complete'
	`).Scan(&dataType, &isNullable, &columnDefault); err != nil {
		t.Fatalf("read information_schema.columns for pull_request_heads.attribution_complete: %v", err)
	}
	if dataType != "boolean" || isNullable != "NO" || columnDefault != "true" {
		t.Fatalf("pull_request_heads.attribution_complete = (type %q, nullable %q, default %q), want (boolean, NO, true)",
			dataType, isNullable, columnDefault)
	}

	// The release before's insert and update, which name no attribution_complete.
	if _, err := store.Pool.Exec(ctx, `
		update pull_request_heads set attribution_complete = false where repo = 'acme/widgets' and number = 2
	`); err != nil {
		t.Fatalf("store #2 incomplete: %v", err)
	}
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key, attribution_source, event_at, checked_at)
		values ('acme/widgets', 4, 'dddd', 'open', 'ACME-1', 'branch', now(), now())`,
		`update pull_request_heads set head_sha = 'eeee', issue_key = 'ACME-1', attribution_source = 'branch', checked_at = now()
		where repo = 'acme/widgets' and number = 2`,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("the release before's write %q: %v", statement, err)
		}
	}
	if got := read(4); !got.complete {
		t.Errorf("the row the release before inserted reads complete %v, want true, the column's default", got.complete)
	}
	if got := read(2); got.complete {
		t.Errorf("the row the release before updated reads complete %v, want false, as this release last wrote it", got.complete)
	}
}
