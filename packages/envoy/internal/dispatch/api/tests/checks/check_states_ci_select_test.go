//go:build testhooks

package checks_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func settlerCIOf(t *testing.T, rig *testserver.CheckStatesRig, number int, sha string) *model.CheckCI {
	t.Helper()
	answers, err := apiMoveDelivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: rig.Database.Pool}, cievents.DispatchChecks{},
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

func wholeReadAsked(t *testing.T, rig *testserver.CheckStatesRig, number int) string {
	t.Helper()
	var sha *string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`,
		apitest.CiJobRepository, number).Scan(&sha); err != nil {
		t.Fatalf("read #%d's request for a whole read: %v", number, err)
	}
	if sha == nil {
		return ""
	}
	return *sha
}

func listenerSettlerCIOf(t *testing.T, rig *testserver.CheckStatesRig, number int, sha, wholeRead string) (*model.CheckCI, apiMoveDelivery.CiWholeReadsForTest) {
	t.Helper()
	answers, _, whole, err := apiMoveDelivery.CheckStatesListenerCIAtForTest(t.Context(), rig.Listener.Reader, *checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: apitest.CiJobRepository, Sha: sha,
		Checks:       []displaymodel.CheckBlock{apitest.StateCheckBlock("k3", apitest.CheckStatesJob)},
		PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number, WholeRead: wholeRead})}}))

	if err != nil {
		t.Fatalf("the settler's read of #%d at %.7s: %v", number, sha, err)
	}
	return checkkit.CheckStateCICiOfForTest(answers["k3"]), whole
}

func rewriteAsBuildBefore(t *testing.T, rig *testserver.CheckStatesRig, number int, sha string) {
	t.Helper()
	key := cirecord.Key(apitest.CiSettlementOwner, apitest.CiSettlementName, strconv.Itoa(number), sha)
	entry, err := rig.Listener.Bucket().Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read the record of #%d: %v", number, err)
	}
	var record map[string]any
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode the record of #%d: %v", number, err)
	}
	delete(record, "runs")
	delete(record, "runs_whole")
	delete(record, "suite_facts")
	checks, _ := record["checks"].(map[string]any)
	for _, check := range checks {
		run, _ := check.(map[string]any)
		delete(run, "suite_id")
		delete(run, "started_at")
		delete(run, "completed_at")
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode the record of #%d: %v", number, err)
	}
	if _, err := rig.Listener.Bucket().Update(testnats.Context(t), key, encoded, entry.Revision()); err != nil {
		t.Fatalf("write the record of #%d as the build before: %v", number, err)
	}
}

// TestTheSettlerReadsUnreadWhereTheRecordLacksASuiteInLegacyMode: #70 is open at H1, and the listener's record
// holds k3's run, a success of GitHub Actions in suite 501, with no workflow_run delivery of that
// suite. The settle publishes k3 unknown for read_failed, its detail naming suite 501, and asks for
// a whole read of H1 on #70's row. Once the delivery lands, a pull_request run, the next settle
// publishes k3 yes and clears the request. A run of acme-lint in suite 502, with no delivery, then
// changes nothing of k3, which needs no suite but 501, and the settle asks no whole read for it;
// a request another issue's settle left on the row stands, since the record no longer holds every
// suite of its runs; once 502's delivery lands, the settle clears it. A request made between a
// settle's read of the row and its write stands too, whether that settle read no request or an
// earlier one of the same commit: GitHub can have listed a run since. #71, open at H2, holds a run of
// k3's job in suite 503, which the CI reconcile's listing of the head's workflow runs did not give:
// k3 reads unread there, its detail naming the listing. It fails at main, whose settler takes the
// record's run of k3 and reads no suite.
func TestTheSettlerReadsUnreadWhereTheRecordLacksASuiteInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
	owner, name := apitest.CiSettlementOwner, apitest.CiSettlementName
	rig.Listener.ActionsRun(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, 501, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WantEvents(t, "suite 501 has no facts", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
	if asked := wholeReadAsked(t, rig, 70); asked != apitest.EachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q, want H1", asked)
	}
	if ci, _ := listenerSettlerCIOf(t, rig, 70, apitest.EachHeadH1, apitest.EachHeadH1); ci.Case != checkkit.CiCaseReadFailedForTest || !strings.Contains(ci.Detail, "501") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed naming suite 501", ci.State, ci.Case, ci.Detail)
	}

	rig.Listener.WorkflowRun(owner, name, 70, apitest.EachHeadH1, 501, apitest.CiWorkflowPath, "pull_request", 7501, 1, apitest.CiAttemptStartedAt)
	rig.Owe(t, rig.Issue)
	wantCISuccess(t, "suite 501's delivery landed", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q once the record holds every suite, want none", asked)
	}

	rig.Listener.ActionsRun(owner, name, 70, apitest.EachHeadH1, "acme-lint", 902, 502, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	rig.Owe(t, rig.Issue)
	if events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1); len(events) != 0 {
		t.Fatalf("acme-lint's run in suite 502 moved k3: %v, want nothing", apitest.EventLines(events))
	}
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q while suite 502, which no check of the issue needs, has no facts, want none", asked)
	}
	rig.Exec(t, `update pull_request_heads set ci_read_whole_sha = head_sha where repo = $1 and number = 70`, apitest.CiJobRepository)
	rig.Owe(t, rig.Issue)
	if events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1); len(events) != 0 {
		t.Fatalf("acme-lint's run in suite 502 moved k3: %v, want nothing", apitest.EventLines(events))
	}
	if asked := wholeReadAsked(t, rig, 70); asked != apitest.EachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q while suite 502 has no facts, want H1, the request another settle left", asked)
	}
	rig.Listener.WorkflowRun(owner, name, 70, apitest.EachHeadH1, 502, ".github/workflows/lint.yaml", "pull_request", 7502, 1, apitest.CiAttemptStartedAt)
	rig.Owe(t, rig.Issue)
	testserver.SettleOwed(t, rig)
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q once suite 502's delivery landed, want none", asked)
	}

	overtaken := rig.SettlerOf(t, (*api.ServerDepsForTest(rig.Served)), "a settle a request overtakes", *core.NewCheckStatesHooksForTest(core.CheckStatesHooksFieldsForTest{AfterCompute: func(string) {
		if err := delivery.RequestCIWholeReads(t.Context(), rig.Database.Pool,
			[]delivery.CIWholeRead{{Repo: apitest.CiJobRepository, Number: 70, SHA: apitest.EachHeadH1}}); err != nil {
			t.Errorf("ask a whole read of #70: %v", err)
		}
	}}))
	for _, read := range []string{"no request", "the request before it"} {
		rig.Owe(t, rig.Issue)
		settleBy(t, rig, overtaken)
		if asked := wholeReadAsked(t, rig, 70); asked != apitest.EachHeadH1 {
			t.Fatalf("#70's row asks a whole read of %q after a request landed between the read of a settle that read %s and its write, want H1", asked, read)
		}
	}

	rig.Listener.ActionsRun(owner, name, 71, eachHeadH2, apitest.CheckStatesJob, 903, 503, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	listed := contracts.CIHead{Owner: owner, Repo: name, Number: "71", SHA: eachHeadH2}
	if _, err := rig.Listener.Writer().RecordWorkflowRuns(testnats.Context(t), listed, nil, nil); err != nil {
		t.Fatalf("the listing of #71's workflow runs: %v", err)
	}
	if ci, _ := listenerSettlerCIOf(t, rig, 71, eachHeadH2, ""); ci.Case != checkkit.CiCaseReadFailedForTest ||
		!strings.Contains(ci.Detail, "listing of the head's workflow runs did not give check suite 503") {
		t.Fatalf("k3 at H2 reads %s/%s %q, want unread for read_failed naming the listing that did not give suite 503", ci.State, ci.Case, ci.Detail)
	}
}

// TestTheSettlerReadsUnreadWhereTheRunsAreNotWholeInLegacyMode: #70 is open at H1, whose record the head's
// listener made with k3's run in progress; a writer of the build before then writes the record
// once, dropping its runs member and whole mark, and the head's listener writes the run's success,
// with its suite's delivery, once more. The settle publishes k3 unknown for read_failed, its detail
// saying the runs are not whole, and asks for a whole read of H1 on #70's row. Once the CI
// reconcile's whole read writes the head's runs and workflow runs (cistore.Writer.RecordHeadRuns,
// RecordWorkflowRuns), the next settle publishes k3 yes and clears the request. It fails at main,
// whose settler takes the record's run of k3 whatever its record lost.
func TestTheSettlerReadsUnreadWhereTheRunsAreNotWholeInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
	owner, name := apitest.CiSettlementOwner, apitest.CiSettlementName
	rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "", apitest.CiRunStartedAt)
	rewriteAsBuildBefore(t, rig, 70, apitest.EachHeadH1)
	rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	if st := rig.Listener.State(owner, name, 70, apitest.EachHeadH1); st.RunsWhole {
		t.Fatalf("the record of #70 is whole after the build before wrote it, want it not whole")
	}
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WantEvents(t, "runs not whole", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
	if asked := wholeReadAsked(t, rig, 70); asked != apitest.EachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q, want H1", asked)
	}
	if ci, _ := listenerSettlerCIOf(t, rig, 70, apitest.EachHeadH1, apitest.EachHeadH1); ci.Case != checkkit.CiCaseReadFailedForTest || !strings.Contains(ci.Detail, "whole") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed saying the runs are not whole", ci.State, ci.Case, ci.Detail)
	}

	head := contracts.CIHead{Owner: owner, Repo: name, Number: "70", SHA: apitest.EachHeadH1}
	writer := rig.Listener.Writer()
	if _, err := writer.RecordWorkflowRuns(testnats.Context(t), head, []contracts.SuiteEventObservation{{Owner: owner, Repo: name,
		Number: "70", SHA: apitest.EachHeadH1, SuiteID: "901", Event: "pull_request", Path: apitest.CiWorkflowPath, RunID: "901", Attempt: 1,
		RunStartedAt: apitest.CiAttemptStartedAt}}, []string{"901"}); err != nil {
		t.Fatalf("the whole read's workflow runs: %v", err)
	}
	if _, err := writer.RecordHeadRuns(testnats.Context(t), head, cirecord.HeadListing{Runs: []contracts.CIObservation{{Owner: owner, Repo: name, Number: "70",
		SHA: apitest.EachHeadH1, CheckName: apitest.CheckStatesJob, CheckRunID: 901, Status: "completed", Conclusion: "success",
		ObservedAt: apitest.CiRunCompletedAt, StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt,
		AppID: contracts.GithubActionsAppID, SuiteID: "901"}}}); err != nil {
		t.Fatalf("the whole read's check runs: %v", err)
	}
	rig.Owe(t, rig.Issue)
	wantCISuccess(t, "the whole read", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q after the whole read, want none", asked)
	}
}

// TestTheSettlerAsksNoWholeReadAtAFormerHead: #70 opens at H1, whose runs a writer of the build
// before left not whole, and a settle asks a whole read of H1 in one statement. Once #70 moves to
// H2, the settle that reads H1 as #70's former head, its runs still not whole, sends no statement
// that asks a whole read: a request names a current head alone.
func TestTheSettlerAsksNoWholeReadAtAFormerHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
	owner, name := apitest.CiSettlementOwner, apitest.CiSettlementName
	rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	rewriteAsBuildBefore(t, rig, 70, apitest.EachHeadH1)
	counted, statements := rig.CountedSettler(t, "a counted settle")
	pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(0))
	since := statements.Mark()
	testserver.SettleOwedBy(t, rig.Database, counted)
	if asks := ciWholeReadAsks(statements, since); asks != 1 {
		t.Fatalf("the settle of #70 at H1, whose runs are not whole, sent %d statements that ask a whole read, want 1", asks)
	}

	pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, apitest.FormerSecond(10))
	since = statements.Mark()
	testserver.SettleOwedBy(t, rig.Database, counted)
	if asks := ciWholeReadAsks(statements, since); asks != 0 {
		t.Fatalf("the settle that read H1 as #70's former head sent %d statements that ask a whole read, want none", asks)
	}
}

// TestTheSettlerNamesEachRunsWorkflowRunWhereNoneDecidesInLegacyMode: #70 is open at H1, whose record holds two
// runs of k3's job, each a pull_request run of a workflow file of its own with its delivery: a
// success in suite 501 of workflow run 7501 and a failure in suite 502 of workflow run 7502. No run
// decides, and the settler's detail names each run with its workflow run.
func TestTheSettlerNamesEachRunsWorkflowRunWhereNoneDecidesInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
	owner, name := apitest.CiSettlementOwner, apitest.CiSettlementName
	rig.Listener.ActionsRun(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, 501, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	rig.Listener.WorkflowRun(owner, name, 70, apitest.EachHeadH1, 501, apitest.CiWorkflowPath, "pull_request", 7501, 1, apitest.CiAttemptStartedAt)
	rig.Listener.ActionsRun(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, 502, "completed", "failure", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	rig.Listener.WorkflowRun(owner, name, 70, apitest.EachHeadH1, 502, ".github/workflows/nightly.yaml", "pull_request", 7502, 1, apitest.CiAttemptStartedAt)
	ci, _ := listenerSettlerCIOf(t, rig, 70, apitest.EachHeadH1, "")
	if !strings.Contains(ci.Detail, "(workflow run 7501, success,") || !strings.Contains(ci.Detail, "(workflow run 7502, failure,") {
		t.Fatalf("k3 reads %s/%s %q, want a detail naming workflow run 7501's success and workflow run 7502's failure", ci.State, ci.Case, ci.Detail)
	}
}

// TestTheSettlerSendsGitHubNoRequestInLegacyMode: the settler's process holds a GitHub App key, and its GitHub
// answers every request 500 and logs it (gitHubTrap). One settle reads three open heads: #70 at
// H1, whose record lacks the facts of k3's suite; #71 at H2, whose runs a writer of the build
// before left not whole; and #72 at H3, whose record holds all the selection needs. It publishes k3
// unknown for read_failed at H1 and H2 and yes at H3, and GitHub logs no request: the settler lists
// no workflow run and reads no check run, whatever the record lacks. It fails at main, whose
// settler reads no suite.
func TestTheSettlerSendsGitHubNoRequestInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
	owner, name := apitest.CiSettlementOwner, apitest.CiSettlementName
	rig.Listener.ActionsRun(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, 501, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	rig.Listener.Webhook(owner, name, 71, eachHeadH2, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	rewriteAsBuildBefore(t, rig, 71, eachHeadH2)
	rig.Listener.Webhook(owner, name, 72, eachHeadH3, apitest.CheckStatesJob, 903, "completed", "success", apitest.CiRunCompletedAt)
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

// TestTheSettlerReadsTheMapItsHeadsRepositoryNamesInLegacyMode: ACME-1's repository's CI checks map, in force
// through its head row, gives k3's acme-unit the names acme-unit / a and acme-unit / b in its
// place. #70 is open at H1, whose record holds a success of each of the two in a suite of its own,
// with its delivery, and no run of acme-unit: the settle publishes k3 yes, through the map, as the
// results read decides it, and a settle reads the maps in one statement. Once the version in force
// is one whose entries do not decode, the read of the settle's maps fails, and the next settle
// keeps k3's published pass, publishes nothing and leaves a mark to read again. It fails at a
// settler that reads no map.
func TestTheSettlerReadsTheMapItsHeadsRepositoryNamesInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
	owner, name := apitest.CiSettlementOwner, apitest.CiSettlementName
	apitest.StoreCIChecksMap(t, rig.Database, apitest.CiJobRepository, apitest.CiMapCommit, nil, nil, map[string][]string{apitest.CheckStatesJob: {"acme-unit / a", "acme-unit / b"}})
	rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, "acme-unit / a", 901, "completed", "success", apitest.CiRunCompletedAt)
	rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, "acme-unit / b", 902, "completed", "success", apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	wantCISuccess(t, "the mapped runs passed", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	counted, statements := rig.CountedSettler(t, "a counted settle")
	rig.Owe(t, rig.Issue)
	since := statements.Mark()
	settleBy(t, rig, counted)
	if reads := ciMapReads(statements, since); reads != 1 {
		t.Fatalf("a settle sent %d statements that read the CI checks maps, want 1", reads)
	}

	rig.Exec(t, `update ci_check_maps set entries = jsonb_build_object($2::text, jsonb_build_array(5)) where repo = $1`, apitest.CiJobRepository, apitest.CheckStatesJob)
	rig.Owe(t, rig.Issue)
	read := markIDs(apitest.MarksHeld(t, rig.Database, rig.Issue))
	apitest.WantEvents(t, "the map does not decode", testserver.SettleOwed(t, rig))
	wantPublished(t, "the map does not decode", rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
	left := apitest.MarksHeld(t, rig.Database, rig.Issue)
	if len(left) != 1 || slices.Contains(read, left[0].Id) {
		t.Fatalf("the settle left the marks %+v of the read ones %v, want one new mark to read the map again", left, read)
	}
}

func ciWholeReadAsks(counter *apitest.StatementCounter, since int) int {
	counter.Mu.Lock()
	defer counter.Mu.Unlock()
	asks := 0
	for _, statement := range counter.Sent[since:] {
		if strings.Contains(statement.Sql, "set ci_read_whole_sha = v.sha") {
			asks++
		}
	}
	return asks
}
