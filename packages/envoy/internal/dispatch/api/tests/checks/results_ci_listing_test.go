//go:build testhooks

package checks_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// GitHub can list one check run under two names, as when the run is renamed between two pages of
// the listing. A read keeps the run under the name a check asks for: the failure GitHub lists as
// go-test on the second page, after the same run under another name on the first, fails c1.
func TestACheckRunListedUnderTwoNamesIsReadUnderTheNameACheckAsks(t *testing.T) {
	t.Parallel()
	handler, database, github := resultsGitHubCheckRuns(t)
	issue := testserver.IssueInRepository(t, handler, "RESRN", "acme/widgets", "A check run renamed between two pages")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "merged", issue.Key)
	listed := []map[string]any{apitest.CompletedRun(30, apitest.CiCheckRun+" (renamed)", "success")}
	for index := range 99 {
		listed = append(listed, apitest.CompletedRun(int64(1000+index), fmt.Sprintf("other-%d", index), "success"))
	}
	github.Set(apitest.HeadCommit, append(listed, apitest.CompletedRun(30, apitest.CiCheckRun, "failure"))...)

	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:30" {
		t.Fatalf("c1's ci = %+v, want a fail from run 30, which the second page lists as %s", check.CI, apitest.CiCheckRun)
	}
	if check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("c1 stands %+v, want no", check.PassStands)
	}
}
