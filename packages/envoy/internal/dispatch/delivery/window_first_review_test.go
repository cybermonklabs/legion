package delivery

import (
	"encoding/json"
	"testing"
	"time"
)

func TestIssueTimelineKeepsFirstReviewAcrossReconcile(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedWindowHead(t, ctx, pool, repo, 7, "main")
	const submitted = `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","head_sha":"head-7","author":"alice[bot]","review_id":"70","state":"approved","commit_id":"head-7","submitted_at":"2026-01-01T00:00:00Z"}`
	if wrote, err := RecordWindowEnvelope(ctx, pool, []string{repo}, submitted); err != nil || !wrote {
		t.Fatalf("record the first review: wrote %t, %v", wrote, err)
	}
	var pull windowGitHubPull
	if err := json.Unmarshal([]byte(`{"number": 7, "state": "OPEN", "headRefOid": "head-7", "baseRefName": "main"}`), &pull); err != nil {
		t.Fatal(err)
	}
	r := &WindowReconcile{pool: pool}
	reconcile := func(open bool) {
		t.Helper()
		var started time.Time
		if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&started); err != nil {
			t.Fatal(err)
		}
		if wrote, err := r.writePull(ctx, windowRepo{full: repo}, pull, open, started); err != nil || !wrote {
			t.Fatalf("write the completed reconcile read (open = %t): wrote %t, %v", open, wrote, err)
		}
	}
	expectFirstReview := func(stage string) {
		t.Helper()
		var first *time.Time
		if err := pool.QueryRow(ctx, `select (to_jsonb(f)->>'first_review_at')::timestamptz from pull_request_window_facts f
			where repo = $1 and number = 7`, repo).Scan(&first); err != nil {
			t.Fatalf("%s: read first review at: %v", stage, err)
		}
		const want = "2026-01-01T00:00:00Z"
		if first == nil || first.UTC().Format(time.RFC3339) != want {
			t.Errorf("%s: first review = %v, want %s", stage, first, want)
		}
	}
	reconcile(true)
	expectFirstReview("after the reconcile of the open pull request")
	pull.State, pull.Head = "MERGED", "head-merged"
	reconcile(false)
	expectFirstReview("after the reconcile of the merged pull request")
}
