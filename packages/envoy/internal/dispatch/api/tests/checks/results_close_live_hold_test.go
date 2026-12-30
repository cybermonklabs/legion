//go:build testhooks

package checks_test

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	closeHoldCheck  = "after-merge"
	closeHoldMerge  = apitest.AfterMergeM
	closeHoldResult = apitest.AfterMergeC1
)

func TestVerifiedCloseReadsAnUnstoredMergeHold(t *testing.T) {
	t.Parallel()
	handler, database, issue, comparisons := setupCloseWithUnstoredMergeHold(t)
	revision := apitest.IssueLastSeq(t, database, issue)
	reply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": revision,
	}, "alice")
	if got := comparisons.Load(); got != 1 {
		t.Errorf("verified close compared result %s with merge %s %d times, want one", closeHoldResult, closeHoldMerge, got)
	}
	testserver.WantClosed(t, reply, core.CloseOutcomeClosedForTest)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestCloseDryRunReadsAnUnstoredMergeHoldWithoutStoringIt(t *testing.T) {
	t.Parallel()
	handler, database, issue, comparisons := setupCloseWithUnstoredMergeHold(t)
	preview := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(issue), map[string]any{
		"status": "done", "dry_run": true,
	}, "alice")
	if got := comparisons.Load(); got != 1 {
		t.Errorf("close dry-run compared result %s with merge %s %d times, want one", closeHoldResult, closeHoldMerge, got)
	}
	if got := closeMergeHoldRows(t, database); got != 0 {
		t.Errorf("close dry-run stored %d answers for the comparison, want none", got)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	apitest.RequireTaken(t, "preview the close with a pass at a descendant of the merge", preview, http.StatusOK)
	answer := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, preview)
	if len(answer.Changed) != 1 || answer.Changed[0].Key != issue || answer.Changed[0].Status != "done" {
		t.Fatalf("close dry-run planned %+v, want only %s to become done", answer.Changed, issue)
	}
}

func setupCloseWithUnstoredMergeHold(t *testing.T) (http.Handler, *store.Store, string, *atomic.Int32) {
	t.Helper()
	const repo = apitest.CloseRepo
	const branch = "main"
	const pull = 12
	var comparisons atomic.Int32
	handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, branch,
		func(base, head string) (int, string) {
			switch {
			case base == closeHoldResult && head == closeHoldMerge:
				comparisons.Add(1)
				return http.StatusOK, "behind"
			case base == branch && (head == closeHoldMerge || head == closeHoldResult):
				return http.StatusOK, "behind"
			default:
				return http.StatusOK, "diverged"
			}
		})
	issue := testserver.IssueInRepository(t, handler, "CHOLD", repo, "Close after testing a descendant of the merge").Key
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
		apitest.CiCheckBlock(closeHoldCheck, `when="after_merge"`))
	apitest.ApproveVersion(t, handler, verification.Artifact.ID, "alice", 1)
	apitest.WriteKnownMergeOnBase(t, database, repo, pull, apitest.HeadCommit, issue, branch, closeHoldMerge)
	apitest.VerifyFixturePullRepository(t, database, repo, pull)
	apitest.WriteResultsDefaultBranch(t, database, repo, branch)
	apitest.WriteResultsBranchMembership(t, database, repo, branch, closeHoldResult, []string{closeHoldMerge, closeHoldResult}, nil)

	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	testserver.RecordAfterMerge(t, writer, issue, closeHoldCheck, "tester", "pass", closeHoldResult)
	if err := delivery.RecordCommitPullCoverage(t.Context(), database.Pool, repo, closeHoldResult, "read", time.Now()); err != nil {
		t.Fatalf("store pull request coverage for the result commit: %v", err)
	}
	if got := closeMergeHoldRows(t, database); got != 0 {
		t.Fatalf("setup stored %d answers for the comparison, want none", got)
	}
	if got := comparisons.Load(); got != 0 {
		t.Fatalf("setup compared the two commits %d times, want none", got)
	}
	return handler, database, issue, &comparisons
}

func closeMergeHoldRows(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select count(*) from commit_holds
		where repo = lower($1) and commit_sha = $2 and merge_sha = $3`, apitest.CloseRepo, closeHoldResult, closeHoldMerge)
}
