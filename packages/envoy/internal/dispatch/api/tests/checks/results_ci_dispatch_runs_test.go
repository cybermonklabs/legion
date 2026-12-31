//go:build testhooks

package checks_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARunDispatchWritesIsNoCIEvidenceInTheRoutesAndTheSettler holds the results routes and the
// settler to what cievents' TestARunDispatchWritesIsNoCIEvidence holds SelectionInput to, on a
// server and a settler whose Dispatch checks name the approval check: at #7's head Dispatch's
// record holds, each whole, a passing unit-tests of App 15368, a failing merge-window run of the
// window's App, a failing Legion merge order run, a legion-verdict run of the verdict App, a run of
// the approval check by its App and one of another App. Both results routes and the settler read
// unit-tests passing from run 91 alone. c2's ci_check is Legion merge order, a check Dispatch's or
// Legion's own processes post, which no write may introduce (INVALID_CI_CHECK): a browser's write,
// which settlement repairs only once it runs, stores it as a build before that rule stored it
// through the API. The reads apply the same rule (validCICheck), so both routes read c2 with no CI
// and no result, and the settler gives it no CI answer: the window's failing run is neither c2's
// failure nor its absence.
// Mutants: the read keeping a ci_check that names one of those checks (c2 reads absent, its only run
// one Dispatch writes; fails); that and SelectionInput keeping the runs Dispatch writes (c2 reads
// the window run's failure; fails).
func TestARunDispatchWritesIsNoCIEvidenceInTheRoutesAndTheSettler(t *testing.T) {
	t.Parallel()
	const verdictApp, windowApp = 5341241, 5341305
	dispatch := cievents.DispatchChecks{Approval: ciApprovalCheck}
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.CiRecord, options.DispatchChecks = apitest.NewCIRecordRig(t), dispatch
	options.BrowserPeers, options.Settle = true, time.Hour
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESDW", "acme/widgets", "Dispatch's own runs at a head")
	c1 := apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="unit-tests"`)
	c2 := func(name string) string {
		return apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+name+`"`)
	}
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", c1+"\n"+c2("lint"))
	apitest.WriteBrowserDocument(t, testserver.RoutedDocuments(t, served), verification.Artifact.ID, c1+"\n"+c2("Legion merge order"))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	run := func(id int64, name, conclusion string, app int64, slug string) map[string]any {
		r := apitest.CompletedRun(id, name, conclusion)
		r["app"] = map[string]any{"id": app, "slug": slug}
		return r
	}
	apitest.DeliverCIRuns(t, options.CiRecord, "acme/widgets", apitest.HeadCommit, []map[string]any{
		apitest.CompletedRun(91, "unit-tests", "success"),
		run(92, "merge-window", "failure", windowApp, "legion-merge-window"),
		run(93, "Legion merge order", "failure", windowApp, "legion-merge-window"),
		run(94, "legion-verdict", "success", verdictApp, "legion-verdict"),
		run(95, ciApprovalCheck.Name, "success", ciApprovalCheck.AppID, "legion-verification"),
		run(96, ciApprovalCheck.Name, "success", 57789, "another-app"),
	})
	for _, route := range testserver.CiReadsRoutes {
		checks := route.Checks(t, handler, issue.Key)
		if c1 := checks["c1"]; c1.CI == nil || c1.CI.State != model.CIStatePass || len(c1.Results) != 1 || c1.Results[0].ID != "ci-run:91" {
			t.Errorf("%s: c1 (unit-tests) reads ci %+v with results %+v, want the pass of run 91", route.Name, c1.CI, c1.Results)
		}
		c2, held := checks["c2"]
		if !held || c2.CICheck != "Legion merge order" {
			t.Fatalf("%s: c2 reads %+v (held %t), want the stored check whose ci_check is Legion merge order", route.Name, c2, held)
		}
		if c2.CI != nil || len(c2.Results) != 0 {
			t.Errorf("%s: c2 (Legion merge order) reads ci %+v with results %+v, want no CI and no result", route.Name, c2.CI, c2.Results)
		}
	}
	if current := testserver.DocumentMarkdown(t, handler, verification.Artifact.ID); !strings.Contains(current, `ci_check="Legion merge order"`) {
		t.Fatalf("verification.md after the reads = %q, want the browser's ci_check still stored", current)
	}
	answers, err := delivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: database.Pool}, dispatch,
		*core.NewCheckStateHeadForTest(core.CheckStateHeadFieldsForTest{Repo: "acme/widgets", Sha: apitest.HeadCommit, PullRequests: []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 7})},
			Checks: []displaymodel.CheckBlock{apitest.StateCheckBlock("k1", "unit-tests"), apitest.StateCheckBlock("k2", "Legion merge order")}}))
	if err != nil {
		t.Fatalf("the settler's read of #7: %v", err)
	}
	if ci := core.CheckStateCICiOfForTest(answers["k1"]); ci == nil || ci.State != model.CIStatePass {
		t.Errorf("the settler reads unit-tests %+v, want its pass", ci)
	}
	if answer, held := answers["k2"]; held {
		t.Errorf("the settler reads Legion merge order %+v, want no CI answer", core.CheckStateCICiOfForTest(answer))
	}
	apitest.RequireNoCIReadOfGitHub(t, github, "the reads of Dispatch's own runs")
}
