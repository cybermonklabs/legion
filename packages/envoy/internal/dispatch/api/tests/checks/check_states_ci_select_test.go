//go:build testhooks

package checks_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func settlerCIOf(t *testing.T, rig *testserver.CheckStatesRig, number int, sha string) *model.CheckCI {
	t.Helper()
	answers, err := apidelivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: rig.Database.Pool}, cievents.DispatchChecks{},
		*checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: apitest.CiJobRepository, Sha: sha, Checks: []displaymodel.CheckBlock{apitest.StateCheckBlock("k3", apitest.CheckStatesJob)},
			PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number})}}))
	if err != nil {
		t.Fatalf("the settler's read of #%d at %.7s: %v", number, sha, err)
	}
	return checkkit.CheckStateCICiOfForTest(answers["k3"])
}

func shortSuite(t *testing.T, rig *testserver.CheckStatesRig, sha string, id int64) {
	t.Helper()
	rig.Ci.ActionsRun(apitest.CiJobRepository, sha, apitest.CheckStatesJob, id, id, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	rig.Ci.W().Suite(cieventstest.Suite{Repo: apitest.CiJobRepository, SHA: sha, ID: id, Count: 2, RunID: id, Attempt: 1,
		Path: apitest.CiWorkflowPath, Event: "pull_request", StartedAt: apitest.CiTime(t, apitest.CiAttemptStartedAt)})
}

// TestTheSettlerReadsUnreadWhereTheRecordLacksASuite: #70 is open at H1, and Dispatch's CI record
// holds k3's run, a success of GitHub Actions in suite 501, with no completion of that suite and no
// workflow run of it. The settle publishes k3 unknown for read_failed, its detail naming suite 501.
// Once the suite's workflow_run and check_suite deliveries land, their batch marks ACME-1 and the
// settle publishes k3 yes. A run of acme-lint in suite 502, with no delivery of its suite, then
// changes nothing of k3, which the gap of suite 502 does not touch. It fails where the settler
// reads a run whose suite the record lacks as its conclusion (k3 yes at once), and where the gap of
// suite 502 is read as a mark of the whole head (k3 moves back to unknown).
func TestTheSettlerReadsUnreadWhereTheRecordLacksASuite(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, 501, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WantEvents(t, "suite 501 has no facts", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
	if ci := settlerCIOf(t, rig, 70, apitest.EachHeadH1); ci.Case != checkkit.CiCaseReadFailedForTest || !strings.Contains(ci.Detail, "501") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed naming suite 501", ci.State, ci.Case, ci.Detail)
	}

	rig.Ci.WorkflowRun(apitest.CiJobRepository, apitest.EachHeadH1, 501, apitest.CiWorkflowPath, "pull_request", 7501, 1, apitest.CiAttemptStartedAt)
	wantCISuccess(t, "suite 501's delivery landed", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)

	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, "acme-lint", 902, 502, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	if events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1); len(events) != 0 {
		t.Fatalf("acme-lint's run in suite 502 moved k3: %v, want nothing", apitest.EventLines(events))
	}
	wantPublished(t, "acme-lint's run in suite 502", rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
}

// TestTheSettlerReadsUnreadWhereTheRunsAreNotWhole: #70 is open at H1, and Dispatch's CI record
// holds k3's run, a success in suite 901, whose completion counts two runs while the record holds
// one (shortSuite): the record does not hold every run of the suite, and the one it lacks may be
// k3's fail. The settle publishes k3 unknown for read_failed, its detail saying the suite counts
// more runs than the record holds. Once the delivery of the suite's other run, acme-lint's, lands,
// its batch marks ACME-1, and the next settle decides k3 from the record alone and publishes it
// yes. It fails where the settler takes the record's run of k3 whatever the record lacks (k3 yes
// at once).
func TestTheSettlerReadsUnreadWhereTheRunsAreNotWhole(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	shortSuite(t, rig, apitest.EachHeadH1, 901)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WantEvents(t, "runs not whole", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
	if ci := settlerCIOf(t, rig, 70, apitest.EachHeadH1); ci.Case != checkkit.CiCaseReadFailedForTest || !strings.Contains(ci.Detail, "counts more runs") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed saying suite 901 counts more runs than the record holds", ci.State, ci.Case, ci.Detail)
	}

	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, "acme-lint", 902, 901, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks == 0 {
		t.Fatalf("the delivery of suite 901's other run left no mark of %s", rig.Issue)
	}
	wantCISuccess(t, "the suite's other run landed", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	if logged := rig.Github.Logged(); len(logged) != 0 {
		t.Fatalf("the settles asked GitHub %v, want nothing", logged)
	}
}

// TestTheSettlerNamesEachRunsWorkflowRunWhereNoneDecides: #70 is open at H1, and Dispatch's CI
// record holds two runs of k3's job, each a pull_request run of a workflow file of its own with its
// suite's workflow_run and check_suite deliveries: a success in suite 501 of workflow run 7501 and a
// failure in suite 502 of workflow run 7502. No run decides, and the settler's detail names each run
// with its workflow run.
func TestTheSettlerNamesEachRunsWorkflowRunWhereNoneDecides(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, 501, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	rig.Ci.WorkflowRun(apitest.CiJobRepository, apitest.EachHeadH1, 501, apitest.CiWorkflowPath, "pull_request", 7501, 1, apitest.CiAttemptStartedAt)
	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 902, 502, "completed", "failure", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	rig.Ci.WorkflowRun(apitest.CiJobRepository, apitest.EachHeadH1, 502, ".github/workflows/nightly.yaml", "pull_request", 7502, 1, apitest.CiAttemptStartedAt)
	ci := settlerCIOf(t, rig, 70, apitest.EachHeadH1)
	if !strings.Contains(ci.Detail, "(workflow run 7501, success,") || !strings.Contains(ci.Detail, "(workflow run 7502, failure,") {
		t.Fatalf("k3 reads %s/%s %q, want a detail naming workflow run 7501's success and workflow run 7502's failure", ci.State, ci.Case, ci.Detail)
	}
}

// TestTheSettlerSendsGitHubNoRequest: the settler's process holds a GitHub App key, and its GitHub
// answers every request 500 and logs it (gitHubTrap). One settle reads three open heads: #70 at
// H1, whose record lacks the completion of k3's suite; #71 at H2, whose record holds a suite that
// counts more runs than it holds (shortSuite); and #72 at H3, whose record holds all the selection
// needs. It publishes k3 unknown for read_failed at H1 and H2 and yes at H3, and GitHub logs no
// request: the settler lists no workflow run and reads no check run, whatever the record lacks. It
// fails at a settler that reads GitHub where the record lacks a fact.
func TestTheSettlerSendsGitHubNoRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, 501, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	shortSuite(t, rig, eachHeadH2, 902)
	rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH3, apitest.CheckStatesJob, 903, "completed", "success", apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH2, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 72, eachHeadH3, "open", rig.Issue)
	events := testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "a suite with no facts", apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1), apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
	apitest.WantEvents(t, "runs not whole", apitest.EventsOfCheck(events, "k3", eachHeadH2), apitest.StateWant{Check: "k3", Head: eachHeadH2, State: "unknown", Reason: "read_failed"})
	wantCISuccess(t, "a record that holds all", apitest.EventsOfCheck(events, "k3", eachHeadH3), eachHeadH3)
	if logged := rig.Github.Logged(); len(logged) != 0 {
		t.Fatalf("the settle asked GitHub %v, want nothing", logged)
	}
}

func TestTheSettlerReadsTheMapItsHeadsRepositoryNames(t *testing.T) {
	t.Parallel()
	t.Run("renamed jobs and live read failure", ciMapRenamedJobsAndLiveFailure)
	t.Run("unchanged recovery at scale", ciMapOutageAtScale)
}

func ciMapRenamedJobsAndLiveFailure(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	rig.Exec(t, `update projects set default_repo = $1 where key = $2`, repo, apitest.CiJobProject)
	apitest.StoreCIChecksMap(t, rig.Database, repo, apitest.CiMapCommit, nil, nil, map[string][]string{apitest.CheckStatesJob: {"acme-unit / a", "acme-unit / b"}})
	rig.Ci.Webhook(repo, apitest.EachHeadH1, "acme-unit / a", 901, "completed", "success", apitest.CiRunCompletedAt)
	rig.Ci.Webhook(repo, apitest.EachHeadH1, "acme-unit / b", 902, "completed", "success", apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, repo, 70, apitest.EachHeadH1, "open", rig.Issue)
	wantCISuccess(t, "the mapped runs passed", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	counted, statements := rig.CountedSettler(t, "a counted settle")
	rig.Owe(t, rig.Issue)
	since := statements.Mark()
	settleBy(t, rig, counted)
	if reads := ciMapReads(statements, since); reads != 1 {
		t.Fatalf("a settle sent %d statements that read the CI checks maps, want 1", reads)
	}
	wantLiveCheckReadsDiscloseAFailedCIMapRead(t, rig)
}
