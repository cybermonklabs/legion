package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestPullRequestMergeWalksShareTheirDepthBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tx, err := openTestStore(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `create temporary table pull_request_heads (
		repo text, number int, base_ref text, head_sha text, state text, merge_commit_sha text,
		issue_key text, merged_at timestamptz, attribution_rule int) on commit drop`); err != nil {
		t.Fatal(err)
	}
	for number := range 11 {
		if _, err := tx.Exec(ctx, `insert into pull_request_heads values ('acme/widgets', $1, 'main', $2, 'merged', $3, $4, now(), 1)`,
			number, fmt.Sprintf("head-%d", number), fmt.Sprintf("head-%d", number+1), fmt.Sprintf("ISSUE-%d", number)); err != nil {
			t.Fatal(err)
		}
	}
	var terminal int
	if err := tx.QueryRow(ctx, `select j.number from pull_request_heads h `+PullRequestMergeTargetJoin+` where h.number = 0`).Scan(&terminal); err != nil || terminal != 8 {
		t.Fatalf("forward walk ended at %d, %v; want the eighth joined pull request", terminal, err)
	}
	rows, err := tx.Query(ctx, PullRequestMergeSourceIssues(`select * from pull_request_heads where number = 10`))
	if err != nil {
		t.Fatal(err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(issues)
	want := []string{"ISSUE-10", "ISSUE-2", "ISSUE-3", "ISSUE-4", "ISSUE-5", "ISSUE-6", "ISSUE-7", "ISSUE-8", "ISSUE-9"}
	if !slices.Equal(issues, want) {
		t.Fatalf("reverse walk issues = %v, want the source and its eight joined predecessors %v", issues, want)
	}
}
