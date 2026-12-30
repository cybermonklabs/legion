//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestResultsUseTheNewerBranchMembershipLearnedByClose(t *testing.T) {
	t.Parallel()
	const (
		repo, branch = apitest.CloseCheckRepo, "main"
		block        = "k9"
		merge        = "1111111111111111111111111111111111111111"
		descendant   = "2222222222222222222222222222222222222222"
		tip          = "3333333333333333333333333333333333333333"
	)
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, branch,
		func(base, head string) (int, string) {
			if base == branch && head == descendant {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", repo, "Close learns newer branch membership").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock(block, `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, repo, 12, merge, issue, branch, merge)
	ctx, pool := t.Context(), database.Pool
	compared := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	if err := delivery.RecordDefaultBranch(ctx, pool, repo, branch, compared, "pull_request"); err != nil {
		t.Fatalf("record the default branch: %v", err)
	}
	if _, accepted, err := delivery.RecordBranchTip(ctx, pool, repo, branch, tip, compared); err != nil || !accepted {
		t.Fatalf("record the current tip: accepted=%t, %v", accepted, err)
	}
	if err := delivery.RecordCommitOnBranch(ctx, pool, repo, branch, merge, true, tip, compared); err != nil {
		t.Fatalf("record the merge's branch membership: %v", err)
	}
	if err := delivery.RecordCommitOnBranch(ctx, pool, repo, branch, descendant, false, tip, compared); err != nil {
		t.Fatalf("record the earlier negative at the current tip: %v", err)
	}
	if err := delivery.RecordCommitHolds(ctx, pool, repo, descendant, merge, true, compared); err != nil {
		t.Fatalf("record the descendant's ancestry: %v", err)
	}
	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	pass := testserver.RecordAfterMerge(t, writer, issue, block, "tester", "pass", descendant)
	if err := delivery.RecordCommitPullCoverage(ctx, pool, repo, descendant, "read", compared); err != nil {
		t.Fatalf("record the descendant's pull request coverage: %v", err)
	}

	before := len(github.Requests())
	for _, route := range testserver.CiReadsRoutes {
		checks := route.Checks(t, handler, issue)
		read := coldRead{what: route.Name + " before close", checks: checks}
		coldStands(t, read, block, pass, descendant, model.CommitOtherCommit, "")
		if stands := checks[block].PassStands; stands.Answer != model.PassStandsNo {
			t.Errorf("%s before close: pass stands %+v, want no with the earlier negative", route.Name, stands)
		}
	}
	if sent := github.Requests()[before:]; len(sent) != 0 {
		t.Errorf("reads of the earlier negative sent GitHub requests: %s", coldRequestsText(sent))
	}

	startClose := len(github.Requests())
	apitest.RequireTaken(t, "close learns that main now carries the descendant", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
	wantPath := "/repos/" + repo + "/compare/" + branch + "..." + descendant
	compares := 0
	for _, sent := range github.Requests()[startClose:] {
		if sent.Method == http.MethodGet && sent.Path == wantPath {
			compares++
		}
	}
	if compares != 1 {
		t.Fatalf("close sent %d comparisons of the descendant with the branch, want one", compares)
	}
	var onBranch bool
	var checked time.Time
	if err := pool.QueryRow(ctx, `
		select on_branch, checked_at from branch_commits where repo = $1 and branch = $2 and sha = $3`, repo, branch, descendant).
		Scan(&onBranch, &checked); err != nil || !onBranch || !checked.After(compared) {
		t.Fatalf("close stored branch membership %t at %s, error %v, want a yes newer than %s", onBranch, checked, err, compared)
	}

	before = len(github.Requests())
	for _, route := range testserver.CiReadsRoutes {
		checks := route.Checks(t, handler, issue)
		read := coldRead{what: route.Name + " after close", checks: checks}
		coldStands(t, read, block, pass, descendant, model.CommitAtBasis, "")
		coldPassStands(t, read, block, model.PassStandsYes, "")
	}
	if sent := github.Requests()[before:]; len(sent) != 0 {
		t.Errorf("reads after close sent GitHub requests: %s", coldRequestsText(sent))
	}
}
