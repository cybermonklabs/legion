package delivery

import (
	"context"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// mergeColumns is what a head row says of a pull request's merge: its state, the merge commit and
// merge time it stores ("" and nil for none: an open row's insert stores an empty merge commit),
// and whether a read has stamped it.
type mergeColumns struct {
	state       string
	mergeCommit string
	mergedAt    *time.Time
	read        bool
}

func readMergeColumns(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) mergeColumns {
	t.Helper()
	var row mergeColumns
	if err := pool.QueryRow(ctx, `
		select state, coalesce(merge_commit_sha, ''), merged_at, checked_at is not null
		from pull_request_heads where repo = $1 and number = $2`, repo, number).
		Scan(&row.state, &row.mergeCommit, &row.mergedAt, &row.read); err != nil {
		t.Fatalf("read the head row of %s#%d: %v", repo, number, err)
	}
	return row
}

// branchCommitsHeld counts the yes answers branch_commits keeps for sha on main of acme/widgets:
// the fact a stored merge seeds (UpsertPullRequestHead).
func branchCommitsHeld(t *testing.T, ctx context.Context, pool *store.Pool, sha string) int {
	t.Helper()
	var held int
	if err := pool.QueryRow(ctx, `
		select count(*) from branch_commits where repo = 'acme/widgets' and branch = 'main' and sha = $1`, sha).Scan(&held); err != nil {
		t.Fatalf("read branch_commits for %s: %v", sha, err)
	}
	return held
}

// mergedEnvelope is a `pull_request` envelope of acme/widgets#number that says the pull request
// merged at head, with the merge commit and time it claims. Its head is a fork's, so neither the
// envelope nor GitHub's answer has the attribution page commit messages: each test counts the one
// read of the pull request alone.
func mergedEnvelope(number, head, mergeCommit, mergedAt string) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "state": "closed", "repo": "acme/widgets", "number": number,
		"author": "octocat", "title": "the work", "body": "", "head_ref": "a-branch", "head_sha": head,
		"head_repo": "stranger/widgets", "base_ref": "main", "url": "https://github.com/acme/widgets/pull/" + number,
		"updated_at": mergedAt, "merged_at": mergedAt, "merge_commit_sha": mergeCommit,
	}
}

// pullAnswer is GitHub's answer for acme/widgets#number at head, from a fork's branch: merged when
// mergedAt is not "", with mergeCommit as its merge commit, and in state otherwise.
func pullAnswer(number int, head, state, mergeCommit, mergedAt, updatedAt string) map[string]any {
	answer := map[string]any{
		"number": number, "title": "the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
		"state": state, "merged": mergedAt != "", "merge_commit_sha": mergeCommit, "updated_at": updatedAt,
		"user": map[string]any{"login": "octocat"},
		"head": map[string]any{"ref": "a-branch", "sha": head, "repo": map[string]any{"full_name": "stranger/widgets"}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"archived": false}},
	}
	if mergedAt != "" {
		answer["merged_at"] = mergedAt
	}
	return answer
}

// A merged `pull_request` envelope is a hint that GitHub may have merged the pull request, never
// the merge itself: any session that can put a message on the GitHub lane can put this one there.
// The head row takes the merge only from GitHub's answer to one read of the pull request, so an
// envelope GitHub contradicts leaves the row as GitHub answers it -- open, with no merge commit, no
// merge time and no branch commit seeded -- for that one read and no other.
//
// The control is a head write that takes the state, the merge commit and the merge time from the
// envelope: the row is then merged at the forged commit, which branch_commits holds on main.
func TestAMergedEnvelopeGitHubContradictsLeavesTheRowUnmergedForOneRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		head   = "8181818181818181818181818181818181818181"
		forged = "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0"
		test   = "7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e"
	)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/81", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, pullAnswer(81, head, "open", test, "", "2026-03-01T00:00:01Z"))
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())

	if _, err := intake.handlePullRequestEnvelope(ctx, nil, mergedEnvelope("81", head, forged, "2026-03-01T00:00:00Z")); err != nil {
		t.Fatalf("handle the merged envelope: %v", err)
	}
	row := readMergeColumns(t, ctx, pool, "acme/widgets", 81)
	if row.state != "open" || row.mergeCommit != "" || row.mergedAt != nil || !row.read {
		t.Fatalf("#81 after an envelope GitHub contradicts = %+v, want open as GitHub answered it, with no merge commit or time, read", row)
	}
	if held := branchCommitsHeld(t, ctx, pool, forged); held != 0 {
		t.Fatalf("branch_commits holds the forged merge commit %s on main %d times, want none", forged, held)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("GitHub was asked for #81 %d times, want once", got)
	}
}

// An envelope whose merge GitHub confirms stores the merge GitHub answered: its merge commit and its
// merge time, and the branch commit that merge proves, whatever the envelope claimed of either.
// The control is a head write that takes the merge commit and time from the envelope.
func TestAMergedEnvelopeGitHubConfirmsStoresGitHubsMerge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		head    = "8282828282828282828282828282828282828282"
		claimed = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		merge   = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
	)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/82", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, pullAnswer(82, head, "closed", merge, "2026-03-02T00:00:05Z", "2026-03-02T00:00:06Z"))
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())

	if _, err := intake.handlePullRequestEnvelope(ctx, nil, mergedEnvelope("82", head, claimed, "2026-03-02T00:00:00Z")); err != nil {
		t.Fatalf("handle the merged envelope: %v", err)
	}
	row := readMergeColumns(t, ctx, pool, "acme/widgets", 82)
	wantAt := time.Date(2026, 3, 2, 0, 0, 5, 0, time.UTC)
	if row.state != "merged" || row.mergeCommit != merge || row.mergedAt == nil || !row.mergedAt.Equal(wantAt) {
		t.Fatalf("#82 after a merge GitHub confirms = %+v, want merged at GitHub's commit %s and time %s", row, merge, wantAt)
	}
	if held := branchCommitsHeld(t, ctx, pool, merge); held != 1 {
		t.Fatalf("branch_commits holds GitHub's merge commit on main %d times, want once", held)
	}
	if held := branchCommitsHeld(t, ctx, pool, claimed); held != 0 {
		t.Fatalf("branch_commits holds the envelope's claimed merge commit %d times, want none", held)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("GitHub was asked for #82 %d times, want once", got)
	}
}

// A read of the pull request that fails stores nothing of the envelope's merge: the row keeps the
// open pull request it held, unread, so the reconcile's next pass reads it from GitHub
// (ListStalePullRequestHeads) and the merge is owed to that read, never taken from the envelope.
// The control is a fallback that writes the envelope's merge when the read fails.
func TestAMergeReadThatFailsStoresNoMergeAndOwesTheRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		head   = "8383838383838383838383838383838383838383"
		forged = "f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3"
	)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/83", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"Service Unavailable"}`))
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	opened := mergedEnvelope("83", head, "", "2026-03-03T00:00:00Z")
	opened["action"], opened["merged"], opened["state"], opened["merged_at"] = "opened", "false", "open", ""
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, opened); err != nil {
		t.Fatalf("handle the opened envelope: %v", err)
	}

	if _, err := intake.handlePullRequestEnvelope(ctx, nil, mergedEnvelope("83", head, forged, "2026-03-03T00:01:00Z")); err != nil {
		t.Fatalf("handle the merged envelope: %v", err)
	}
	row := readMergeColumns(t, ctx, pool, "acme/widgets", 83)
	if row.state != "open" || row.mergeCommit != "" || row.mergedAt != nil || row.read {
		t.Fatalf("#83 after a merge read that failed = %+v, want open with no merge, unread", row)
	}
	if held := branchCommitsHeld(t, ctx, pool, forged); held != 0 {
		t.Fatalf("branch_commits holds the unconfirmed merge commit %d times, want none", held)
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(stale) != 1 || stale[0].Number != 83 {
		t.Fatalf("the reconcile's next batch = %+v, want #83: its merge is owed to a read", stale)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("GitHub was asked for #83 %d times, want once", got)
	}
}

// A merged envelope of a pull request whose row a read already stored merged asks GitHub nothing:
// the merge is GitHub's already, and no write takes a merge away (headWriteKeepsMerge). The
// control is a head write that reads every merged envelope's pull request.
func TestAMergedEnvelopeOfAMergedRowReadsNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		head  = "8484848484848484848484848484848484848484"
		merge = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
	)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/84", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, pullAnswer(84, head, "closed", merge, "2026-03-04T00:00:00Z", "2026-03-04T00:00:00Z"))
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, mergedEnvelope("84", head, merge, "2026-03-04T00:00:00Z")); err != nil {
		t.Fatalf("handle the merged envelope: %v", err)
	}
	labeled := mergedEnvelope("84", head, merge, "2026-03-04T00:05:00Z")
	labeled["action"] = "labeled"
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, labeled); err != nil {
		t.Fatalf("handle the labeled envelope: %v", err)
	}
	if row := readMergeColumns(t, ctx, pool, "acme/widgets", 84); row.state != "merged" || row.mergeCommit != merge {
		t.Fatalf("#84 after a later envelope = %+v, want the merge the read stored", row)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("GitHub was asked for #84 %d times, want once: the second envelope found the merge stored", got)
	}
}

// A failed merge read owes the read whatever the row held: a row stored closed and read, by an
// event later than the merged envelope, which the event write leaves as it is (headLaidRules), is
// left open and unread too, so the reconcile's next batch reads it (ListStalePullRequestHeads),
// which lists no closed row. The control is a failed read that relies on the event write alone:
// the row stays closed and read, and no pass reads its merge.
func TestAFailedMergeReadOwesTheReadOfAClosedRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const head = "8585858585858585858585858585858585858585"
	later, read := time.Date(2026, 3, 5, 1, 0, 0, 0, time.UTC), time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 85, HeadSHA: head, HeadRef: "a-branch",
		BaseRef: "main", State: "closed", AttributionSource: "none", AttributionComplete: true, EventAt: &later, CheckedAt: &read}); err != nil {
		t.Fatalf("seed the closed row of #85: %v", err)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/85", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"Service Unavailable"}`))
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, mergedEnvelope("85", head, "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5", "2026-03-05T00:00:00Z")); err != nil {
		t.Fatalf("handle the merged envelope: %v", err)
	}
	if row := readMergeColumns(t, ctx, pool, "acme/widgets", 85); row.state != "open" || row.read {
		t.Fatalf("#85 after a failed merge read = %+v, want open and unread", row)
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(stale) != 1 || stale[0].Number != 85 {
		t.Fatalf("the reconcile's next batch = %+v, want #85", stale)
	}
}
