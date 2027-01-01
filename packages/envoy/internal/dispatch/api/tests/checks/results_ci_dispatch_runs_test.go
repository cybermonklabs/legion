//go:build testhooks

package checks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestARunDispatchWritesIsNoCIEvidenceInTheRoutesAndTheSettler holds the results routes and the
// settler to what cievents' TestARunDispatchWritesIsNoCIEvidence holds SelectionInput to, on a
// server and a settler whose Dispatch checks name the verdict App and the approval check: at #7's
// head Dispatch's record holds, each whole, a passing unit-tests of App 15368, a failing
// merge-window run of the window's App, a failing Legion merge order run, a legion-verdict run of
// the verdict App, a Legion verification run of the approval App and one of another App. Both
// results routes and the settler read unit-tests passing; c2, whose ci_check is Legion merge order
// and whose only run at the head is the window's own failing one, reads absent in both routes and
// the settler, its detail ending "a run Dispatch writes proves no check.", never failed. c2 names
// the window's Legion merge order run, not merge-window, because a Verification document cannot
// name merge-window in ci_check (the document's self-dependent rule refuses merge-bot and
// merge-window). Mutant: the list not applied in SelectionInput (c2 reads the window run's failure;
// fails).
func TestARunDispatchWritesIsNoCIEvidenceInTheRoutesAndTheSettler(t *testing.T) {
	t.Parallel()
	const verdictApp, windowApp = 5341241, 5341305
	dispatch := cievents.DispatchChecks{VerdictAppID: "5341241", Approval: ciApprovalCheck}
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.CiRecord, options.DispatchChecks = apitest.NewCIRecordRig(t), dispatch
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESDW", "acme/widgets", "Dispatch's own runs at a head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="unit-tests"`)+"\n"+
			apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="Legion merge order"`))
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
		c2 := checks["c2"]
		apitest.AssertCI(t, c2, "Legion merge order", model.CIStateNoResult, checkkit.CiCaseAbsentForTest, apitest.CiUnconcludedLineOf("c2", "Legion merge order", checkkit.CiCaseAbsentForTest))
		if !strings.HasSuffix(c2.CI.Detail, "a run Dispatch writes proves no check.") {
			t.Errorf("%s: c2's detail %q does not end saying a run Dispatch writes proves no check", route.Name, c2.CI.Detail)
		}
	}
	answers, err := delivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: database.Pool}, dispatch,
		*checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: "acme/widgets", Sha: apitest.HeadCommit, PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 7})},
			Checks: []displaymodel.CheckBlock{apitest.StateCheckBlock("k1", "unit-tests"), apitest.StateCheckBlock("k2", "Legion merge order")}}))
	if err != nil {
		t.Fatalf("the settler's read of #7: %v", err)
	}
	if ci := checkkit.CheckStateCICiOfForTest(answers["k1"]); ci == nil || ci.State != model.CIStatePass {
		t.Errorf("the settler reads unit-tests %+v, want its pass", ci)
	}
	if ci := checkkit.CheckStateCICiOfForTest(answers["k2"]); ci == nil || ci.State != model.CIStateNoResult || ci.Case != checkkit.CiCaseAbsentForTest {
		t.Errorf("the settler reads Legion merge order %+v, want no result, absent", ci)
	}
	apitest.RequireNoCIReadOfGitHub(t, github, "the reads of Dispatch's own runs")
}
