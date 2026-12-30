//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const branchCommitRead = "join branch_commit_reads"

func countedResults(t *testing.T, handler http.Handler, issue string) apitest.IssueResults {
	t.Helper()
	response := apitest.CountedGet(t, handler, "/api/v1/issues/"+issue+"/results")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.IssueResults](t, response)
}

func countSent(statements []string, part string) int {
	count := 0
	for _, statement := range statements {
		if strings.Contains(statement, part) {
			count++
		}
	}
	return count
}

// TestABranchAnswerIsReadOncePerKey checks that a results request reads each stored branch
// membership answer once, even when comparing both the result and the check against the branch.
func TestABranchAnswerIsReadOncePerKey(t *testing.T) {
	t.Parallel()
	tip := fmt.Sprintf("%040x", 0x1ff)
	sent := &testserver.RoundTrips{}
	options := testserver.ResultsGitHubOptions(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/" + parityRepo + "/git/ref/heads/main", Handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q}}`, tip)
		}})
	options.Tracer = sent
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "REPB", parityRepo, "A trunk check")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.ParityDefaultBranchCheck)
	const commits = 3
	shas, ids := latencyResults(t, handler, issue.Key, "d1", commits)
	testserver.AwaitBackgroundWrites(t, served)
	pool, now := database.Pool, served.ResultsNow()
	apitest.WriteResultsDefaultBranch(t, database, parityRepo, "main")
	if _, accepted, err := delivery.RecordBranchTip(t.Context(), pool, parityRepo, "main", tip, now); err != nil || !accepted {
		t.Fatalf("store main's tip %.7s: accepted=%t, %v", tip, accepted, err)
	}
	for _, sha := range shas {
		if err := delivery.RecordCommitOnBranch(t.Context(), pool, parityRepo, "main", sha, false, tip, now); err != nil {
			t.Fatalf("store that main at %.7s does not hold %.7s: %v", tip, sha, err)
		}
	}
	sent.Take()

	read := countedResults(t, handler, issue.Key)
	queries, batched := sent.TakeBatched()
	statements := append(queries, batched...)

	assertLatencyResults(t, read, "d1", ids, model.CommitOtherCommit)
	if reads := countSent(statements, branchCommitRead); reads != commits {
		t.Errorf("the request made %d stored branch membership reads for %d commits of one branch, want once each", reads, commits)
	}
}
