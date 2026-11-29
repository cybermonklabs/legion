package delivery

// Tests from the acceptance of cybermonklabs/legion#6267 (plan task T3 of dispatch://INFRA-6534).
// At 4e471861e6a1, TestABotReviewerIsOneRowWhicheverPathWroteIt,
// TestAReviewWithNoAuthorMarksOnlyItsPullRequestUnread and TestALatePushDoesNotMoveTheBaseBack
// failed, each on a defect the change after it fixed; TestASettlementsRunningChecksAreNoFailedChecks
// passed there and pins a clause of c-ready that no test drove (a running or queued check is no
// failed check).

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// GitHub names a bot reviewer two ways: the pull_request_review webhook's review.user.login is
// "legion-reviewer[bot]" (REST spelling), and GraphQL's author.login is "legion-reviewer" (the
// reconcile's search; testdata/window_search.json holds 20 such reviews of cybermonklabs/legion).
// pull_request_reviews is keyed by reviewer, so after a reconcile pass the bot's next opinion
// lands in a second row and its approval stands beside its later request for changes: the pull
// request reads as approved, and Ready calls it ready, until the next pass.
func TestABotReviewerIsOneRowWhicheverPathWroteIt(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	pull := windowTestPull(7, "main")
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
		map[string]any{"databaseId": 100, "state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z",
			"author": map[string]any{"login": "legion-reviewer"}, "commit": map[string]any{"oid": "head-7"}},
	}}
	fake.mu.Lock()
	fake.pulls = []map[string]any{pull}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	// The same bot then asks for changes at the same head, and GitHub's webhook names it as it
	// always does.
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
		`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","head_sha":"head-7","author":"legion-reviewer[bot]","review_id":"101","state":"changes_requested","commit_id":"head-7","submitted_at":"2026-01-01T00:05:00Z"}`); err != nil {
		t.Fatal(err)
	}
	rows, err := r.pool.Query(t.Context(), `select reviewer || ' ' || state || ' ' || commit_sha from pull_request_reviews where repo = 'acme/widgets' and number = 7 order by reviewer`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var approvals []mergewindow.Approval
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		got = append(got, line)
		if fields := strings.Fields(line); fields[1] == "APPROVED" {
			approvals = append(approvals, mergewindow.Approval{Reviewer: fields[0], Commit: fields[2]})
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: 7, Head: "head-7", FactsHead: "head-7", ChecksHead: "head-7", Approvals: approvals}, []string{"ci-ok"})
	if len(got) != 1 || !strings.Contains(got[0], "CHANGES_REQUESTED") || ready.Ready {
		t.Fatalf("#7's reviews = %q and Ready = %+v; want the bot's one row, CHANGES_REQUESTED, and #7 not ready", got, ready)
	}
}

// One pull request whose review GitHub answers with no author (GraphQL's PullRequestReview.author
// is nullable; an account deleted since it reviewed is answered null) fails the whole read of
// the repository at head: readPull answers "an opinionated review of #8 is incomplete", so no
// pass ever records the repository's read again, and after 15 minutes every verdict that needs a
// GitHub fact is Not judged (plan-window-md Decision 8). The README's rule is that a read GitHub
// answers but cannot be used for one pull request marks that pull request's facts unread and
// leaves the rest; this test holds the pass to it.
func TestAReviewWithNoAuthorMarksOnlyItsPullRequestUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
	authorless := windowTestPull(8, "main")
	authorless["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
		map[string]any{"databaseId": 80, "state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "author": nil, "commit": map[string]any{"oid": "head-8"}},
	}}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(7, "main"), authorless}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("one pull request's authorless review failed the read of the whole repository: %v", err)
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil || read.Repository == nil {
		t.Fatalf("the repository after the pass = %+v, %v; want its complete read recorded", read.Repository, err)
	}
	if got := factsRow(t, r, 8); !strings.Contains(got, "unread=[") || !strings.Contains(got[strings.Index(got, "unread="):], "reviews") {
		t.Fatalf("#8's facts = %q; want its reviews unread", got)
	}
	if p := windowFactsOf(t, r, 7); len(p.Reviews) != 1 {
		t.Fatalf("#7's reviews = %+v; want alice's approval read beside #8", p.Reviews)
	}
}

// A settlement's running and queued checks are no failed checks: the pull request stays ready
// while its required checks run (spec R2, c-ready's negative control "a running required check
// makes it not ready"). No test at 4e471861e6a1 can fail on this: a settlementFailedChecks or
// cistore.FailedChecks that took running or queued checks as failed passes every window test.
func TestASettlementsRunningChecksAreNoFailedChecks(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "h1", HeadRef: "feature", BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"},
		`{"kind":"checks","repo":"acme/widgets","number":"7","sha":"h1","failed":{"count":1,"checks":["lint"]},"running":{"count":1,"checks":["ci-ok"]},"queued":{"count":1,"checks":["pr-title"]}}`); err != nil {
		t.Fatal(err)
	}
	if got, want := windowRows(t, ctx, pool), "facts head=h1 draft=<nil> queued=false failed=[lint] checks=h1 stack=/:<nil>/<nil> unread=[state]"; got != want {
		t.Fatalf("the window's rows after a settlement with running checks:\n%s\nwant\n%s", got, want)
	}
}

// GitHub does not deliver webhooks in order, and Dispatch's redelivery sweep sends a failed one
// again minutes later. A push to the default branch that arrives after a newer one moves
// merge_window_repositories.base_sha back to the older commit, and the window asks its conflict
// questions against that older main until the next complete reconcile pass. Driven live in the
// acceptance: the real push of cybermonklabs/legion's 7246af3563dd, posted after a pass recorded
// 824cea7ea76f, set base_sha to 7246af3563dd. A push whose before is not the base the row holds
// is not the next move of that base; the reconcile, not the event, settles it.
func TestALatePushDoesNotMoveTheBaseBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'b1', '{}', now())`); err != nil {
		t.Fatal(err)
	}
	for _, push := range []string{
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"b1","after":"b2"}`,
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"b0","after":"b1"}`, // the push of b1, delivered late
	} {
		if _, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"}, push); err != nil {
			t.Fatal(err)
		}
	}
	var base string
	if err := pool.QueryRow(ctx, `select base_sha from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if base != "b2" {
		t.Fatalf("base_sha = %s after the push of b2 and a late push of b1, want b2", base)
	}
}
