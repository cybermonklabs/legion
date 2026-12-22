package delivery

import (
	"errors"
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

func TestResultsHistoryWriterRetainsDefaultBranchFailureUntilProved(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo, by = "acme/widgets", "failed-history-repository-read"
		sha      = "1111111111111111111111111111111111111111"
	)
	started := time.Now()
	if err := RecordResultsPush(ctx, pool, repo, "main", "", sha, "", "", started); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	var recovered atomic.Bool
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		if !recovered.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		mustEncode(t, w, map[string]any{"default_branch": "main", "full_name": repo})
	})
	writer := historyEvidenceWriter{pool: pool, client: fake.newTestClient(), readBound: 15 * time.Second}
	if err := writer.prepareBranch(WithReadID(ctx, by), repo, "", sha); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("fill writer error = %v; want GitHub 502", err)
	}
	branch, state, err := ResultsDefaultBranch(ctx, pool, "Acme/Widgets")
	var failed *EarlierReadError
	if branch != "" || state == RepositoryReadable || !errors.As(err, &failed) ||
		failed.Read.By != by || failed.Read.At.Before(started.Add(-time.Microsecond)) || !strings.Contains(failed.Read.Cause, "502") {
		t.Fatalf("stored default branch = %q, %v, %v (stamp %+v); want only the writer's 502", branch, state, err, failed)
	}
	recovered.Store(true)
	if err := writer.prepareBranch(WithReadID(ctx, "successful-history-repository-read"), repo, "", sha); err != nil {
		t.Fatalf("fill writer recovery: %v", err)
	}
	if branch, state, err := ResultsDefaultBranch(ctx, pool, repo); branch != "main" || state != RepositoryReadable || err != nil {
		t.Fatalf("stored default branch after recovery = %q, %v, %v; want main without a failure", branch, state, err)
	}
}

func TestResultsReconcileRetainsBranchFailureOnlyAtTheComparedTip(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo   = "acme/widgets"
		branch = "Release"
		oldTip = "1111111111111111111111111111111111111111"
		tip    = "2222222222222222222222222222222222222222"
		commit = "3333333333333333333333333333333333333333"
		by     = "failed-real-reconcile-branch-read"
	)
	at := time.Now().Add(-time.Minute)
	if err := RecordResultsPush(ctx, pool, repo, branch, "", oldTip, "", "", at); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, compared_tip, checked_at)
		values ($1, $2, $3, false, $4, $5)
	`, repo, branch, commit, oldTip, at); err != nil {
		t.Fatal(err)
	}
	if err := RecordResultsPush(ctx, pool, repo, branch, oldTip, tip, "", "", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var recovered atomic.Bool
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+tip+"..."+commit, func(w http.ResponseWriter, _ *http.Request) {
		if !recovered.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	client := fake.newTestClient(githubapp.WithLimits(ratelimit.New(pool)))
	if err := repairResultsBranchAnswers(WithReadID(ctx, by), pool, client, repo, branch); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("reconcile error = %v; want GitHub 502", err)
	}
	answers, failures, err := ResultsBranchEvidence(ctx, pool, "Acme/Widgets", branch, []string{commit})
	if err != nil || answers[commit] != BranchUnknown || failures[commit].By != by {
		t.Fatalf("failed exact-tip comparison = %v, %+v, %v; want only the writer's failure", answers[commit], failures[commit], err)
	}
	var savedTip string
	var failure EarlierRead
	err = pool.QueryRow(ctx, `
		select compared_tip, failed_by, failed_at, failure
		from results_branch_failures where repo = $1 and branch = $2 and sha = $3
	`, repo, branch, commit).Scan(&savedTip, &failure.By, &failure.At, &failure.Cause)
	if err != nil || savedTip != tip || failure.By != by || failure.At.Before(at) || !strings.Contains(failure.Cause, "502") {
		t.Fatalf("stored branch failure = %q, %+v, %v; want the writer's 502 at %s", savedTip, failure, err, tip)
	}
	advanced := time.Now()
	const nextTip = "4444444444444444444444444444444444444444"
	if err := RecordResultsPush(ctx, pool, repo, branch, tip, nextTip, "", "", advanced); err != nil {
		t.Fatal(err)
	}
	answers, failures, err = ResultsBranchEvidence(ctx, pool, repo, branch, []string{commit})
	if err != nil || answers[commit] != BranchUnknown || failures[commit] != (EarlierRead{}) {
		t.Fatalf("an old-tip failure explained the new tip: %v, %+v, %v", answers[commit], failures[commit], err)
	}
	if err := RecordResultsPush(ctx, pool, repo, branch, nextTip, commit, "", "", advanced.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	answers, failures, err = ResultsBranchEvidence(ctx, pool, repo, branch, []string{commit})
	if err != nil || answers[commit] != BranchCarries || failures[commit] != (EarlierRead{}) {
		t.Fatalf("a failure shadowed the pushed proof: %v, %+v, %v", answers[commit], failures[commit], err)
	}
	if err := RecordResultsPush(ctx, pool, repo, branch, commit, tip, "", "", advanced.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	recovered.Store(true)
	if err := repairResultsBranchAnswers(WithReadID(ctx, "successful-real-reconcile-branch-read"), pool, client, repo, branch); err != nil {
		t.Fatal(err)
	}
	answers, failures, err = ResultsBranchEvidence(ctx, pool, repo, branch, []string{commit})
	if err != nil || answers[commit] != BranchCarries || failures[commit] != (EarlierRead{}) {
		t.Fatalf("recovered exact-tip comparison = %v, %+v, %v; want carries without failure", answers[commit], failures[commit], err)
	}
	var stillStored bool
	if err := pool.QueryRow(ctx, `select exists(select 1 from results_branch_failures where repo = $1 and branch = $2 and sha = $3)`,
		repo, branch, commit).Scan(&stillStored); err != nil || stillStored {
		t.Fatalf("recovered writer left its earlier diagnostic in storage: %t, %v", stillStored, err)
	}
}
