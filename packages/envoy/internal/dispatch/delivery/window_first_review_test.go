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
	if _, err := pool.Exec(ctx, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ($1, 7, 'bob', 71, 'APPROVED', 'head-7', '2026-01-01T00:01:00Z'),
		       ($1, 7, 'absent', 72, 'APPROVED', 'head-7', '2026-01-01T00:02:00Z')`, repo); err != nil {
		t.Fatal(err)
	}
	var pull windowGitHubPull
	if err := json.Unmarshal([]byte(`{
		"number": 7, "state": "OPEN", "headRefOid": "head-7", "baseRefName": "main",
		"latestOpinionatedReviews": {"nodes": [
			{"databaseId": 73, "state": "CHANGES_REQUESTED", "submittedAt": "2026-01-01T00:03:00Z", "author": {"login": "alice"}, "commit": {"oid": "head-7"}},
			{"databaseId": 74, "state": "APPROVED", "submittedAt": "2026-01-01T00:04:00Z", "author": {"login": "bob"}, "commit": {"oid": "head-7"}}
		]}
	}`), &pull); err != nil {
		t.Fatal(err)
	}
	r := &WindowReconcile{pool: pool}
	reconcile := func(open bool) {
		t.Helper()
		var started time.Time
		if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&started); err != nil {
			t.Fatal(err)
		}
		if wrote, err := r.writePull(ctx, windowRepo{full: repo}, pull, open, started, nil, false); err != nil || !wrote {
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
	expectFirstReview("after replacing the current reviews")
	for _, test := range []struct {
		reviewer, state string
		id              int
	}{
		{"alice", "CHANGES_REQUESTED", 73},
		{"bob", "APPROVED", 74},
	} {
		var id int
		var state string
		var writer bool
		err := pool.QueryRow(ctx, `select review_id, state, write_access
			from pull_request_reviews where repo = $1 and number = 7 and reviewer = $2`, repo, test.reviewer).Scan(&id, &state, &writer)
		if err != nil || id != test.id || state != test.state || !writer {
			t.Fatalf("after reconcile %s has review %d %q, writer %t, %v; want writers-only review %d %s", test.reviewer, id, state, writer, err, test.id, test.state)
		}
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_reviews where repo = $1 and number = 7`, repo).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("after reconcile #7 has %d reviews, %v; want only the two reviewers returned by GitHub", rows, err)
	}
	pull.State, pull.Head = "MERGED", "head-merged"
	reconcile(false)
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_reviews where repo = $1 and number = 7`, repo).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("after merge reconcile #7 has %d reviews, %v; want all current opinions cleared", rows, err)
	}
	expectFirstReview("after merging and clearing the current reviews")
}
