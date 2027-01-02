//go:build testhooks

package checks_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func standingResults(stands displaymodel.CheckPassStands) []string {
	held := slices.Clone(stands.Results)
	for _, subject := range stands.Subjects {
		held = append(held, subject.Results...)
	}
	return slices.Compact(slices.Sorted(slices.Values(held)))
}

func oneHeadResult(t *testing.T, rig *testReportRig, issue, check, verdict string) displaymodel.CheckResult {
	t.Helper()
	answer := testserver.RecordResultAsRole(t, rig.Handler, issue, "tester", apitest.ResultBody(check, verdict, apitest.SpecResultsCommit, nil))
	if answer.Code != http.StatusCreated {
		t.Fatalf("the tester records a %s of %s at the head: %d %s", verdict, check, answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[apitest.RecordedResult](t, answer).Result
}

// TestAnAcceptedTestReportAndAnAgentsResultEachDecideTheirOwnCheckAtOneHead holds one issue with
// two checks at the one head of its pull request. CI's publisher sends the run's test report
// through the intake, whose one test declares the first check and passes; the issue's tester
// records a pass of the second check and a fail of the first at the same head. Each read of the
// checks, at the issue's heads and at that commit, takes the first check's pass from the report
// alone, under the role ci and with the run, attempt and test that decided it, keeps the tester's
// fail of it uncounted and says why, and takes the second check's pass from the tester's result,
// under the tester's role and with no report.
func TestAnAcceptedTestReportAndAnAgentsResultEachDecideTheirOwnCheckAtOneHead(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.SpecResultsProject, "title": "Widgets keep their titles"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create an issue: %d %s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	verification := apitest.CheckStatesBlock("k1", `run="go test ./pkg/..." negative_control="Drop the title from the widget; its test fails."`, "The widget keeps its title.") + "\n" +
		apitest.CheckStatesBlock("k2", `run="widgets serve --check" negative_control="Stop the server; the same command exits 1."`, "The widget server answers its check at the head.")
	uploaded := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": "verification.md", "content": verification})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the Verification document of %s: %d %s", issue, uploaded.Code, uploaded.Body.String())
	}
	revision := rig.revisionOf(t, issue, apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded).Artifact.ID)
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)

	token := rig.token(testReportMerge, func(token *ciphertoken.Introspection) {
		apitest.TestReportOn(token, "pull_request", "refs/pull/12/merge", apitest.TestReportProducer)
	})
	report := apitest.TestReportBody(testReportMerge, "pull_request", "pull_request", []string{testReportBase, apitest.SpecResultsCommit},
		apitest.TestReportDeclared{TestID: declaringTest, File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"})
	sent := rig.send(t, token, report)
	if sent.Code != http.StatusCreated {
		t.Fatalf("the publisher's report answered %d %s, want 201", sent.Code, sent.Body.String())
	}
	if receipt := apitest.DecodeBody[testReportReceipt](t, sent); receipt.ReportID == 0 || len(receipt.Refused) != 0 || len(receipt.Stale) != 0 {
		t.Fatalf("the publisher's report answered %+v, want it stored with no refused or stale declaration", receipt)
	}

	pass := oneHeadResult(t, rig, issue, "k2", "pass")
	if pass.Role != "tester" || pass.NotCounted != "" {
		t.Errorf("the tester's pass of k2 is stored as role %q with not_counted %q, want the tester's and counted", pass.Role, pass.NotCounted)
	}
	fail := oneHeadResult(t, rig, issue, "k1", "fail")
	if fail.Role != "tester" || !strings.Contains(fail.NotCounted, declaringTest) {
		t.Errorf("the tester's fail of k1 is stored as role %q with not_counted %q, want the tester's and a reason that names %s", fail.Role, fail.NotCounted, declaringTest)
	}

	wantReport := declaredReport{
		Commit: apitest.SpecResultsCommit, PullRequest: testReportPull, State: "pass", RunID: 7, RunAttempt: 1, RunKind: "pull_request",
		Workflow: apitest.TestReportProducer, Publisher: apitest.TestReportPublisher, TestedCommit: testReportMerge,
		RunURL: "https://github.com/" + apitest.SpecResultsRepository + "/actions/runs/7/attempts/1",
		Tests:  []declaredTest{{TestID: declaringTest, Outcome: "pass", Revision: revision, Freshness: "fresh"}},
	}
	v1, v2 := "/api/v1/issues/"+issue+"/results", "/api/v2/issues/"+issue+"/checks"
	for _, path := range []string{v1, v2, v1 + "?at=" + apitest.SpecResultsCommit, v2 + "?at=" + apitest.SpecResultsCommit} {
		k1 := declaredCheckAt(t, rig.Handler, path, "k1")
		if k1.PassStands.Answer != "yes" || !slices.Equal(k1.PassStands.Roles, []string{"ci"}) || slices.Contains(standingResults(k1.PassStands), fail.ID) {
			t.Errorf("%s: k1 answers pass_stands %+v, want yes from the accepted report alone, under the role ci", path, k1.PassStands)
		}
		if k1.Report == nil {
			t.Errorf("%s: k1 shows no report, want %+v", path, wantReport)
		} else if got := *k1.Report; got.Commit != wantReport.Commit || got.PullRequest != wantReport.PullRequest || got.State != wantReport.State ||
			got.RunID != wantReport.RunID || got.RunAttempt != wantReport.RunAttempt || got.RunKind != wantReport.RunKind ||
			got.Workflow != wantReport.Workflow || got.Publisher != wantReport.Publisher || got.TestedCommit != wantReport.TestedCommit ||
			got.RunURL != wantReport.RunURL || !slices.Equal(got.Tests, wantReport.Tests) || len(got.MissingTests) != 0 {
			t.Errorf("%s: k1's report is %+v, want %+v", path, got, wantReport)
		}
		if kept := resultOf(t, k1, fail.ID); kept.Session != "ses-tester" || kept.Verdict != "fail" || !strings.Contains(kept.NotCounted, declaringTest) {
			t.Errorf("%s: the tester's fail of k1 reads %+v, want it kept from ses-tester with a not_counted reason that names %s", path, kept, declaringTest)
		}
		k2 := declaredCheckAt(t, rig.Handler, path, "k2")
		if k2.PassStands.Answer != "yes" || !slices.Equal(k2.PassStands.Roles, []string{"tester"}) || !slices.Equal(standingResults(k2.PassStands), []string{pass.ID}) {
			t.Errorf("%s: k2 answers pass_stands %+v, want yes from the tester's pass %s alone", path, k2.PassStands, pass.ID)
		}
		if k2.Report != nil {
			t.Errorf("%s: k2 shows the report %+v, want none: no test declares it", path, *k2.Report)
		}
		if counted := resultOf(t, k2, pass.ID); counted.Session != "ses-tester" || counted.NotCounted != "" {
			t.Errorf("%s: the tester's pass of k2 reads %+v, want it counted from ses-tester", path, counted)
		}
	}
}
