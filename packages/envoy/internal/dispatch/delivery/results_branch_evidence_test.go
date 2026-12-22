package delivery

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
)

func TestDeliveryReconcileRepairsAStaleBranchNoAtTheNewTip(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo   = "acme/widgets"
		branch = "main"
		oldTip = "1111111111111111111111111111111111111111"
		newTip = "2222222222222222222222222222222222222222"
		commit = "3333333333333333333333333333333333333333"
	)
	at := time.Now()
	if err := RecordResultsPush(ctx, pool, repo, branch, "", oldTip, branch, "", at); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, compared_tip, checked_at)
		values ($1, $2, $3, false, $4, $5)
	`, repo, branch, commit, oldTip, at); err != nil {
		t.Fatal(err)
	}
	if err := RecordResultsPush(ctx, pool, repo, branch, oldTip, newTip, branch, "", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	read := func(want BranchAnswer) {
		t.Helper()
		answers, err := ResultsBranchAnswers(ctx, pool, repo, branch, []string{commit})
		if err != nil || answers[commit] != want {
			t.Fatalf("stored answer = %v, %v; want %v", answers[commit], err, want)
		}
	}
	read(BranchUnknown)
	var compares atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+newTip+"..."+commit, func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(githubapp.WithLimits(ratelimit.New(pool))), nil, NewAttributor())
	reconcile.runOnce(ctx)
	read(BranchCarries)
	reconcile.runOnce(ctx)
	if got := compares.Load(); got != 1 {
		t.Fatalf("delivery reconcile sent %d exact-tip comparisons, want 1", got)
	}
}

func TestDeliveryReconcilePreparesThePairForAResultRecordedBeforeMerge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo   = "acme/widgets"
		branch = "main"
		commit = "1111111111111111111111111111111111111111"
		merge  = "2222222222222222222222222222222222222222"
	)
	issue := seedHeadIssue(t, ctx, pool, 380)
	var artifact string
	err := pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, $2, 'verification', 'verification.md', 'doc', '{"kind":"system","id":"test"}')
		returning id::text
	`, issue, deliveryProject).Scan(&artifact)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, verdict, actor, comparison_phase)
		values ($1, $1, $2::uuid, 'after', 1, repeat('0', 64), 'tester', $3, 'pass',
			'{"kind":"user","id":"test"}', 'after_merge')
	`, issue, artifact, commit); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: repo, Number: 380, HeadSHA: commit, HeadRef: "work", BaseRef: branch,
		State: "merged", IssueKey: &issue, AttributionComplete: true, AttributionSource: "branch",
		MergeCommitSHA: merge, MergedAt: &at, CheckedAt: &at, EventAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	if err := RecordResultsPush(ctx, pool, repo, branch, "", merge, branch, "", at); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	var holds, membership atomic.Int32
	fake.handle("GET /repos/acme/widgets/compare/"+commit+"..."+merge, func(w http.ResponseWriter, _ *http.Request) {
		holds.Add(1)
		mustEncode(t, w, map[string]any{"status": "ahead"})
	})
	fake.handle("GET /repos/acme/widgets/compare/"+merge+"..."+commit, func(w http.ResponseWriter, _ *http.Request) {
		membership.Add(1)
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(githubapp.WithLimits(ratelimit.New(pool))), nil, NewAttributor())
	reconcile.runOnce(ctx)
	answer, err := readCommitHold(ctx, pool, repo, commit, merge)
	if err != nil || answer != DoesNotHold {
		t.Fatalf("stored merge comparison = %v, %v; want the proved no", answer, err)
	}
	answers, err := ResultsBranchAnswers(ctx, pool, repo, branch, []string{commit})
	if err != nil || answers[commit] != BranchCarries {
		t.Fatalf("stored branch comparison = %v, %v; want carries", answers[commit], err)
	}
	reconcile.runOnce(ctx)
	if holds.Load() != 1 || membership.Load() != 1 {
		t.Fatalf("got %d merge and %d branch comparisons, want one each", holds.Load(), membership.Load())
	}
}

func TestDeliveryRefreshRetainsFailureWithoutMakingMergeCurrent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo   = "acme/widgets"
		number = 381
	)
	issue := seedHeadIssue(t, ctx, pool, number)
	now := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: repo, Number: number, HeadSHA: strings.Repeat("c", 40), HeadRef: "work", BaseRef: "main",
		State: "merged", IssueKey: &issue, AttributionComplete: false, EventAt: &now,
	}); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/381", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	ctx = WithReadID(ctx, "failed-real-reconcile")
	if err := reconcile.reconcilePullRequestHeads(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	pull, found, err := MergedPullRequestOf(ctx, pool, repo, number, HeadAnswers{})
	if err != nil || !found || pull.Incomplete.By != "failed-real-reconcile" || !strings.Contains(pull.Incomplete.Cause, "502") {
		t.Fatalf("merged head has no failed refresh source: %+v, found=%t, err=%v", pull, found, err)
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, 5)
	if err != nil || len(stale) != 1 || stale[0].Number != number {
		t.Fatalf("the failed row is no longer offered to reconcile: %v, %v", stale, err)
	}
}
