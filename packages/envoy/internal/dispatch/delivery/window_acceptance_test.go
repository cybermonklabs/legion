package delivery

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestARecordsRunningChecksAreNoFailedChecks(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1,
		windowRecordRun{"ci-ok", 1, ""}, windowRecordRun{"lint", 3, "failure"}, windowRecordRun{"pr-title", 2, ""}))
	requireRunningWindowChecks(t, ctx, pool)
}

func TestASettlementsRunningChecksAreNoFailedChecks(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	if _, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"},
		`{"kind":"checks","repo":"acme/widgets","number":"7","sha":"h1","check_runs":[{"name":"ci-ok","id":1},{"name":"lint","id":3,"conclusion":"failure"},{"name":"pr-title","id":2}],"failed":{"count":1,"checks":["lint"]},"running":{"count":1,"checks":["ci-ok"]},"queued":{"count":1,"checks":["pr-title"]}}`); err != nil {
		t.Fatal(err)
	}
	requireRunningWindowChecks(t, ctx, pool)
}

func requireRunningWindowChecks(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	p := windowCurrentChecks(t, ctx, pool)
	if want := "checks=h1 failed=[lint] passed=[] running=[ci-ok pr-title] unread=false"; p != want {
		t.Fatalf("the current check observation = %s, want %s", p, want)
	}
	read, err := readWindowOf(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 })
	if i < 0 {
		t.Fatalf("ReadWindow answered no #7: %+v", read.PullRequests)
	}
	pr := windowPullRequest(read.PullRequests[i])
	pr.GitHubReadiness.Rules = &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
		Checks: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"ci-ok": {15368}}}}
	pr.GitHubReadiness.HeadChecks = &mergewindow.GitHubReadinessChecks{Commit: "h1", Contexts: []mergewindow.GitHubCheckEvidence{
		{Name: "ci-ok", App: 15368, Run: 1, State: "IN_PROGRESS"},
	}}
	pr.GitHubReadiness.MergeChecks = &mergewindow.GitHubReadinessChecks{Commit: "merge-h1"}
	if got := mergewindow.GitHubAdmission(pr, "base", mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission); got.Ready || got.Failed != "ci-ok" || got.Reason != "the required check ci-ok is still running" {
		t.Fatalf("observed pending ci-ok should refuse admission: %+v", got)
	}
}

func TestALatePushDoesNotMoveTheBaseBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, storetest.WindowSeed(`
		insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
		values ('acme/widgets', 'main', 'b1', '{}', now())`)); err != nil {
		t.Fatal(err)
	}
	for _, push := range []string{
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"b1","after":"b2"}`,
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"b0","after":"b1"}`,
	} {
		if _, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"}, push); err != nil {
			t.Fatal(err)
		}
	}
	var base string
	if err := pool.QueryRow(ctx, `select followed_commit from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if base != "b2" {
		t.Fatalf("followed_commit = %s after the push of b2 and a late push of b1, want b2", base)
	}
}
