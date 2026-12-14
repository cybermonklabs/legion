package store

import (
	"context"
	"testing"
)

// commitPullReadsIncompletePastVersion is the migration that adds commit_pull_reads.incomplete_past:
// the issues the incomplete pull requests an answered read named past its commit credit.
const commitPullReadsIncompletePastVersion = 20261214080000

// TestEveryStoredCommitPullReadReadsNoIncompleteHeadPast: every row stored before the migration,
// answered or not, reads incomplete_past null after it, with its answer and its span as they were,
// since no read before this release recorded such a head. The column is a nullable text[] with no
// default, and a row stores the issues a write gives it.
func TestEveryStoredCommitPullReadReadsNoIncompleteHeadPast(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, commitPullReadsIncompletePastVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into commit_pull_reads (repo, sha, not_before, answered) values
			('acme/widgets', 'aaaa', now() + interval '5 minutes', true),
			('acme/widgets', 'bbbb', now() - interval '1 hour', false);
	`); err != nil {
		t.Fatalf("store commit_pull_reads rows before the migration: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, commitPullReadsIncompletePastVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", commitPullReadsIncompletePastVersion, err)
	}

	for _, kase := range []struct {
		sha      string
		answered bool
	}{{"aaaa", true}, {"bbbb", false}} {
		var answered, none bool
		if err := store.Pool.QueryRow(ctx, `
			select answered, incomplete_past is null from commit_pull_reads where repo = 'acme/widgets' and sha = $1
		`, kase.sha).Scan(&answered, &none); err != nil {
			t.Fatalf("read %s: %v", kase.sha, err)
		}
		if answered != kase.answered || !none {
			t.Errorf("%s reads answered %v and no incomplete head past %v after the migration, want answered %v and none",
				kase.sha, answered, none, kase.answered)
		}
	}

	var nullable, typ string
	if err := store.Pool.QueryRow(ctx, `
		select is_nullable, data_type from information_schema.columns
		where table_name = 'commit_pull_reads' and column_name = 'incomplete_past'
	`).Scan(&nullable, &typ); err != nil {
		t.Fatalf("read the column: %v", err)
	}
	if nullable != "YES" || typ != "ARRAY" {
		t.Errorf("commit_pull_reads.incomplete_past is nullable %s, of type %s; want YES and ARRAY", nullable, typ)
	}

	if _, err := store.Pool.Exec(ctx, `
		update commit_pull_reads set incomplete_past = array['', 'ACME-1'] where repo = 'acme/widgets' and sha = 'aaaa'
	`); err != nil {
		t.Fatalf("store incomplete heads past aaaa: %v", err)
	}
	var past []string
	if err := store.Pool.QueryRow(ctx, `
		select incomplete_past from commit_pull_reads where repo = 'acme/widgets' and sha = 'aaaa'
	`).Scan(&past); err != nil {
		t.Fatalf("read aaaa: %v", err)
	}
	if len(past) != 2 || past[0] != "" || past[1] != "ACME-1" {
		t.Errorf("aaaa holds the incomplete heads past %q, want [\"\" ACME-1]", past)
	}
}
