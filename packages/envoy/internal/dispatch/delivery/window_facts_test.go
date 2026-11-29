package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowRows is every row of the window's facts, reviews and merge groups, one line each and
// sorted, without their timestamps: what a test compares after each write.
func windowRows(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select 'facts head=' || head_sha || ' draft=' || coalesce(draft::text, '<nil>') || ' queued=' || queued::text
			|| ' failed=[' || array_to_string(failed_checks, ' ') || '] checks=' || checks_head
			|| ' stack=' || stack_head || '/' || stack_base || ':' || coalesce(stack_number::text, '<nil>') || '/' || coalesce(stack_base_ref, '<nil>')
			|| ' unread=[' || array_to_string(unread, ' ') || ']'
		from pull_request_window_facts
		union all select 'review ' || reviewer || ' ' || review_id || ' ' || state || ' ' || commit_sha from pull_request_reviews
		union all select 'group ' || head_sha || ' ' || head_ref || ' ' || base_sha from merge_window_merge_groups
		order by 1`)
	if err != nil {
		t.Fatalf("read the window's rows: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("read the window's rows: %v", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the window's rows: %v", err)
	}
	return strings.Join(lines, "\n")
}

// A reviewer's opinions arrive in any order: the row keeps the latest by submission time and then
// review id, so an older review delivered late changes nothing. A dismissal dismisses only the
// review it names, and the replay of a dismissed review does not restore it; a newer review does.
func TestWindowReviewOrderingAndDismissal(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, step := range []struct{ id, state, action, want string }{
		{"12", "approved", "submitted", "review alice 12 APPROVED h1"},
		{"11", "changes_requested", "submitted", "review alice 12 APPROVED h1"},
		{"13", "changes_requested", "submitted", "review alice 13 CHANGES_REQUESTED h1"},
		{"12", "approved", "dismissed", "review alice 13 CHANGES_REQUESTED h1"},
		{"13", "changes_requested", "dismissed", "review alice 13 DISMISSED h1"},
		{"13", "approved", "submitted", "review alice 13 DISMISSED h1"},
		{"14", "approved", "submitted", "review alice 14 APPROVED h1"},
	} {
		payload, err := json.Marshal(map[string]string{"kind": "review", "repo": "acme/widgets", "number": "7", "head_sha": "h1", "author": "alice",
			"review_id": step.id, "state": step.state, "action": step.action, "commit_id": "h1", "submitted_at": "2026-01-01T00:00:00Z"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"}, string(payload)); err != nil {
			t.Fatalf("record review %s %s: %v", step.id, step.action, err)
		}
		rows := windowRows(t, ctx, pool)
		if got := rows[strings.Index(rows, "review "):]; got != step.want {
			t.Fatalf("after review %s %s %s the review row is %q, want %q", step.id, step.state, step.action, got, step.want)
		}
	}
}

// ReadWindow answers a subject's stack below it through base-ref chains, up to the default
// branch and no further: an open pull request whose head branch shares the default branch's
// name, as a fork's often does, is no layer of a pull request that lands on the default branch.
// A pull request approved at no commit and not queued is no subject, and its layers are not read
// for it; a closed pull request is not read at all.
func TestReadWindowStopsTheChainAtTheDefaultBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, head := range []PullRequestHead{
		{Number: 1, HeadSHA: "fork", HeadRef: "main", BaseRef: "main", State: "open"},
		{Number: 2, HeadSHA: "bottom", HeadRef: "layer-1", BaseRef: "main", State: "open"},
		{Number: 3, HeadSHA: "top", HeadRef: "layer-2", BaseRef: "layer-1", State: "open"},
		{Number: 4, HeadSHA: "alone", HeadRef: "alone", BaseRef: "main", State: "open"},
		{Number: 5, HeadSHA: "shut", HeadRef: "shut", BaseRef: "main", State: "closed"},
	} {
		head.Repo = "acme/widgets"
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("seed #%d: %v", head.Number, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now());
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ('acme/widgets', 3, 'alice', 1, 'APPROVED', 'top', now()), ('acme/widgets', 5, 'alice', 2, 'APPROVED', 'shut', now())`); err != nil {
		t.Fatal(err)
	}
	read, err := ReadWindow(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	var numbers []string
	for _, p := range read.PullRequests {
		numbers = append(numbers, fmt.Sprint(p.Head.Number))
	}
	if got := strings.Join(numbers, " "); got != "2 3" {
		t.Fatalf("ReadWindow answered #%s, want #2 and #3: the subject #3 and the layer below it, and not the fork #1 whose head branch is named main", got)
	}
}
