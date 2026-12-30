package delivery

import (
	"fmt"
	"testing"
)

// TestASafeSourceProvesACreditOnlyOnACompleteRow holds every reader of a row's proof (headProven)
// to it: the issue's heads (HeadsAttributedTo) and the merged readers (MergeOfIssue,
// MergedPullRequestOf, LandingOf). A branch, an external link or a cited GitHub issue proves a
// credit only where the write that stored it completed, so an incomplete row of a safe source, open
// or merged, is unproven while a complete one is proven; a commit trailer proves a credit only with
// the whole read's marker on a complete row. Control: the safe-source arm without
// attribution_complete, where the incomplete rows of a cited GitHub issue read proven.
func TestASafeSourceProvesACreditOnlyOnACompleteRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 961)
	rows := []struct {
		number           int
		state, source    string
		complete, marked bool
		proven           bool
	}{
		{1, "open", "branch", true, false, true},
		{2, "open", "github_issue_link", false, false, false},
		{3, "merged", "external_link", true, false, true},
		{4, "merged", "github_issue_link", false, false, false},
		{5, "merged", "commit_message", true, true, true},
		{6, "merged", "commit_message", false, true, false},
	}
	want := map[int]bool{}
	for _, row := range rows {
		want[row.number] = row.proven
		merge := ""
		if row.state == "merged" {
			merge = fmt.Sprintf("%040x", 100+row.number)
		}
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				attribution_complete, attribution_whole_read_at, title, url, event_at, checked_at, merge_commit_sha, merged_at)
			values ('acme/widgets', $1::integer, $2, $3, 'main', $4, $5, $6, $7, case when $8::boolean then clock_timestamp() end,
				'The work', 'https://github.com/acme/widgets/pull/' || $1::integer::text, now(), now(), $9,
				case when $4 = 'merged' then now() end)`,
			row.number, fmt.Sprintf("%040x", row.number), fmt.Sprintf("work/%d", row.number), row.state, issue, row.source,
			row.complete, row.marked, merge); err != nil {
			t.Fatalf("store #%d: %v", row.number, err)
		}
	}

	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatalf("read the heads of %s: %v", issue, err)
	}
	if len(heads) != len(rows) {
		t.Fatalf("the heads of %s are %+v, want the %d stored rows", issue, heads, len(rows))
	}
	for _, head := range heads {
		if head.Proven != want[head.Number] {
			t.Errorf("the heads read #%d proven %t, want %t", head.Number, head.Proven, want[head.Number])
		}
	}

	merged, err := NewAttributor().MergeOfIssue(ctx, pool, issue, HeadAnswers{})
	if err != nil {
		t.Fatalf("read the merges of %s: %v", issue, err)
	}
	if len(merged) != 4 {
		t.Fatalf("the merges of %s are %+v, want the 4 merged rows", issue, merged)
	}
	for _, pull := range merged {
		if pull.Proven != want[pull.Number] {
			t.Errorf("the merges of the issue read #%d proven %t, want %t", pull.Number, pull.Proven, want[pull.Number])
		}
	}
	for _, row := range rows {
		if row.state != "merged" {
			continue
		}
		pull, found, err := MergedPullRequestOf(ctx, pool, "acme/widgets", row.number, HeadAnswers{})
		if err != nil || !found || pull.Proven != row.proven {
			t.Errorf("the merged pull request #%d reads %+v, found %t, %v; want it proven %t", row.number, pull, found, err, row.proven)
		}
		landed, err := LandingOf(ctx, pool, "acme/widgets", fmt.Sprintf("work/%d", row.number), HeadAnswers{})
		if err != nil || len(landed) != 1 || landed[0].Proven != row.proven {
			t.Errorf("the landing of work/%d reads %+v, %v; want #%d proven %t", row.number, landed, err, row.number, row.proven)
		}
	}
}
