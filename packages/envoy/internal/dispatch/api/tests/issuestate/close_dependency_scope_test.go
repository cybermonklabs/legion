//go:build testhooks

package issuestate_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func scopedResultDiscoveryRig(t *testing.T) (http.Handler, *store.Store, string) {
	t.Helper()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo, closeTools)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "An unscoped check needs the head a scoped check's result discovers").Key
	apitest.CloseCheckDocument(t, handler, issue,
		apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+apitest.CloseCheckRepo+`"`)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary))
	merged := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", merged)
	testserver.CloseCheckResult(t, handler, issue, "k2", "pass", merged)
	testserver.CloseCheckResult(t, handler, issue, "k1", "fail", apitest.HeadCommit)
	apitest.SeedExec(t, database, "k1's older result is at a commit of the other repository", `
		update check_results set commit_repo = $1 where commit_sha = $2
	`, closeTools, apitest.HeadCommit)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+closeTools+"/pull/91")
	fake.Answers(func(repo, sha string) string {
		if repo == closeTools && sha == apitest.HeadCommit {
			return apitest.OpenPullAt(91, issue)(repo, sha)
		}
		return "[]"
	})
	testserver.ForgetCommitPullReads(t, served)
	closeUnstoredPredicate(t, database, closeTools, apitest.HeadCommit, issue)
	return handler, database, issue
}

func TestAnUnscopedCheckTakesTheHeadAScopedChecksResultDiscovers(t *testing.T) {
	t.Parallel()
	t.Run("results", func(t *testing.T) {
		t.Parallel()
		handler, _, issue := scopedResultDiscoveryRig(t)
		read := apitest.ReadResults(t, handler, issue)
		if k1 := apitest.CheckOf(t, read, "k1").PassStands; k1.Answer != model.PassStandsYes {
			t.Errorf("the scoped k1 stands %+v, want yes at its own repository's merge", k1)
		}
		k2 := apitest.CheckOf(t, read, "k2").PassStands
		discovered := false
		for _, subject := range k2.Subjects {
			discovered = discovered || subject.Basis.Commit == apitest.HeadCommit
		}
		if k2.Answer != model.PassStandsNo || !discovered {
			t.Fatalf("the unscoped k2 stands %+v, want no with the discovered %s head %s as a subject", k2, closeTools, apitest.HeadCommit)
		}
	})
	t.Run("patch", func(t *testing.T) {
		t.Parallel()
		handler, database, issue := scopedResultDiscoveryRig(t)
		apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k2 (no")
		apitest.CloseCheckStatus(t, database, issue, "triage", false)
	})
}
