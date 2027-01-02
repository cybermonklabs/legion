//go:build testhooks

package workflow_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskTesterSettlesOnlyOnTheCurrentChecksOfItsPullFreeJoin(t *testing.T) {
	f, joined := settlementPullFreeJoin(t, true, map[string]any{"id": "control", "role": "tester"})
	createSettlementVerification(t, f)
	const head = apitest.TaskWorkflowHead
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-pull-free-tester")
	binding := f.ConfirmRevision(t, attempt, worker, head)
	view := f.Workflow(t)
	source := apitest.TaskAttemptIn(t, view, joined.Run)
	target := apitest.TaskAttemptIn(t, view, attempt)
	launch := target.LatestLaunch()
	if source.Report == nil || source.Report.Commit != head || workflowstore.ResultPullRequest(&source) != nil ||
		!slices.Equal(target.Inputs, []workflowstore.AttemptInput{{Attempt: joined.Run, Attests: true}}) ||
		launch == nil || launch.Placement == nil || launch.Placement.Revision != head || launch.Placement.PullRequest != 0 {
		t.Fatalf("tester and joiner were not bound to the same revision without a pull request: tester %+v, joiner %+v", target, source)
	}

	const wrongHead = apitest.LifecycleNextHead
	control := f.Take(t, "control", f.Team)
	f.ConfirmRevision(t, control, f.Worker(t, "session-other-revision-tester"), wrongHead)
	recordSettlementCheck(t, f, "proof", wrongHead)
	settleRevisionChecks(t, f)
	if scope := readSettlementCheckScope(t, f, wrongHead); len(scope.RevisionChecks) != 1 ||
		scope.RevisionChecks[0].Check != "proof" || scope.RevisionChecks[0].State != "yes" {
		t.Fatalf("the other revision did not publish a passing check: %+v", scope)
	}
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Tested the joined revision", Verdict: "pass", Commit: head, Body: "{}"})
	requireDecision := func(want report.TaskDecision) {
		t.Helper()
		got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
		if got.Decision != want || got.PassStands != (want == report.TaskPass) {
			t.Fatalf("tester decision = %q, pass stands = %t, want decision %q", got.Decision, got.PassStands, want)
		}
	}
	requireDecision(report.TaskWaiting)

	recordSettlementCheck(t, f, "proof", head)
	computed, err := apidelivery.CheckStatesSettlerComputeForTest(f.Settler, t.Context(), f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	var basis string
	if err := f.Database.Pool.QueryRow(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id()
		where issue_key = $1 returning basis_owed::text`, f.Issue.Key).Scan(&basis); err != nil {
		t.Fatal(err)
	}
	if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0, computed); err != nil {
		t.Fatal(err)
	}
	requireDecision(report.TaskWaiting)
	*apidelivery.CheckStatesComputedBasisOwedForTest(&computed) = &basis
	if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0, computed); err != nil {
		t.Fatal(err)
	}
	requireDecision(report.TaskPass)
	f.RequireStoredDecision(t, receipt.ID, "pass")
}

func TestRecordedCheckPublishesAtTheBoundPullFreeTesterRevision(t *testing.T) {
	f, joined := settlementPullFreeJoin(t, false)
	const check, head = "proof", apitest.TaskWorkflowHead
	testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "Exercise the joined work.")+"\n"+
			apitest.CheckStatesBlock("branch-proof", apitest.CiCheckOrdinary+` branches="other"`, "Exercise a different branch."))
	recordSettlementCheck(t, f, check, apitest.LifecycleNextHead)
	settleRevisionChecks(t, f)
	if before := f.Workflow(t); len(before.Checks) != 0 {
		t.Fatalf("the recorded result created a subject before a tester bound: %+v", before.Checks)
	}

	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-pull-free-tester")
	binding := f.ConfirmRevision(t, attempt, worker, head)
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.JoinedInputAttempt != joined.Run ||
		!slices.Contains(got.Inputs, workflowstore.AttemptInput{Attempt: joined.Run}) {
		t.Fatalf("the tester was not launched on the join it needs: %+v", got)
	}
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Tested the joined revision", Verdict: "pass", Commit: head, Body: "{}"})
	settleRevisionChecks(t, f)
	requireCheck := func(want string) {
		t.Helper()
		view := f.Workflow(t)
		if len(view.PullRequests) != 0 || len(view.Checks) != 1 {
			t.Fatalf("wanted one check set for the bound revision without a pull request, got pulls %+v, checks %+v", view.PullRequests, view.Checks)
		}
		set := view.Checks[0]
		if !set.Current || set.Serial <= 0 || set.Repository != apitest.SettlementRepo || set.Head != head ||
			len(set.Checks) != 1 || set.Checks[0].ID != check || set.Checks[0].State != want || set.Checks[0].Cursor <= 0 {
			t.Fatalf("want a current set at %s with %s in state %s, got %+v", head, check, want, set)
		}
	}
	requireCheck("no")
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.Decision != report.TaskWaiting || got.PassStands {
		t.Fatalf("the check result on a different revision decided the bound test: %+v", got)
	}
	recordSettlementCheck(t, f, check, head)
	settleRevisionChecks(t, f)
	requireCheck("yes")
	f.RequireStoredDecision(t, receipt.ID, "pass")
}

func TestTaskTestersSeparateRevisionAndPullChecksAtTheSameHead(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "pull-test", "role": "tester"})
	const head, branch = apitest.TaskWorkflowHead, "unrelated"
	apitest.SeedExec(t, f.Database, "record the unrelated pull's scope",
		`update pull_request_heads set head_ref = $3 where issue_key = $1 and number = $2`, f.Issue.Key, apitest.SettlementPull, branch)
	testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("revision-proof", apitest.CiCheckOrdinary, "Exercise the revision-only work.")+"\n"+
			apitest.CheckStatesBlock("pull-proof", apitest.CiCheckOrdinary+` branches="`+branch+`"`, "Exercise the unrelated pull."))
	work := f.Take(t, "work", f.Team)
	producer := f.Worker(t, "session-revision-producer")
	f.ReportFor(t, work, f.ConfirmRevision(t, work, producer, head), producer,
		report.Facts{Summary: "Produced work without a pull request", Commit: head, Body: "{}"})
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-revision-tester")
	binding := f.ConfirmRevision(t, test, tester, head)
	pullTest := f.Take(t, "pull-test", f.Team)
	pullTester := f.Worker(t, "session-unrelated-pull-tester")
	pullBinding := f.ConfirmAt(t, pullTest, pullTester, head)
	before := f.Workflow(t)
	source := apitest.TaskAttemptIn(t, before, work)
	target := apitest.TaskAttemptIn(t, before, test)
	if source.Report == nil || source.Report.Commit != head || workflowstore.ResultPullRequest(&source) != nil ||
		!slices.Equal(target.Inputs, []workflowstore.AttemptInput{{Attempt: work, Attests: true}}) {
		t.Fatalf("tester does not attest the exact work at %s without a pull request: tester %+v, work %+v", head, target, source)
	}
	for attempt, want := range map[string]int{test: 0, pullTest: apitest.SettlementPull} {
		held := apitest.TaskAttemptIn(t, before, attempt)
		if launch := held.LatestLaunch(); launch == nil || launch.Placement == nil ||
			launch.Placement.Repository != apitest.SettlementRepo || launch.Placement.Revision != head || launch.Placement.PullRequest != want {
			t.Fatalf("tester %s has the wrong binding for pull %d at %s: %+v", attempt, want, head, launch)
		}
	}

	settle := func(revisionState, pullState string) {
		t.Helper()
		settleRevisionChecks(t, f)
		view := f.Workflow(t)
		if len(view.Checks) != 1 || !view.Checks[0].Current || view.Checks[0].Serial <= 0 ||
			view.Checks[0].Repository != apitest.SettlementRepo || view.Checks[0].Head != head {
			t.Fatalf("want a current check set at the shared revision %s, got %+v", head, view.Checks)
		}
		states := map[string]string{}
		for _, check := range view.Checks[0].Checks {
			if check.Cursor <= 0 {
				t.Fatalf("check %s has no published state: %+v", check.ID, check)
			}
			states[check.ID] = check.State
		}
		if len(states) != 2 || states["revision-proof"] != revisionState || states["pull-proof"] != pullState {
			t.Errorf("settled checks at %s = %v, want revision-proof %s and pull-proof %s", head, states, revisionState, pullState)
		}
		scope := readSettlementCheckScope(t, f, head)
		if !reflect.DeepEqual(scope.Pulls, []workflowstore.PullCheckScope{{
			Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, Branch: branch, Checks: []string{"pull-proof"},
		}}) {
			t.Fatalf("settlement did not publish exactly pull-proof for the unrelated pull: %+v", scope)
		}
		if len(scope.RevisionChecks) != 1 || scope.RevisionChecks[0].Check != "revision-proof" || scope.RevisionChecks[0].State != revisionState {
			t.Fatalf("settlement did not publish exactly revision-proof for the standalone revision: %+v", scope)
		}
	}
	requireStanding := func(receipt report.Receipt, want report.TaskDecision) {
		t.Helper()
		got := apitest.TaskAttemptIn(t, f.Workflow(t), receipt.Run)
		if got.Report == nil || got.Report.ID != receipt.ID || got.Report.Commit != head ||
			got.Decision != want || got.PassStands != (want == report.TaskPass) {
			t.Errorf("receipt %s at %s has decision %q and pass standing %t, want decision %q: %+v",
				receipt.ID, head, got.Decision, got.PassStands, want, got.Report)
		}
	}

	pullProof := recordSettlementCheck(t, f, "pull-proof", head)
	settle("no", "yes")
	revisionReceipt := f.ReportFor(t, test, binding, tester,
		report.Facts{Summary: "Tested the revision-only work", Commit: head, Verdict: "pass", Body: "{}"})
	pullReceipt := f.ReportFor(t, pullTest, pullBinding, pullTester,
		report.Facts{Summary: "Tested the unrelated pull", Commit: head, Verdict: "pass", Body: "{}"})
	requireStanding(revisionReceipt, report.TaskWaiting)
	requireStanding(pullReceipt, report.TaskPass)
	f.RequireStoredDecision(t, pullReceipt.ID, "pass")

	apitest.WantStatus(t, "retract the unrelated pull's check result",
		apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/results/"+pullProof+"/state",
			map[string]string{"state": "retracted", "reason": "The pull measurement used the wrong test input."}, "alice"), http.StatusOK)
	recordSettlementCheck(t, f, "revision-proof", head)
	settle("yes", "no")
	requireStanding(revisionReceipt, report.TaskPass)
	requireStanding(pullReceipt, report.TaskWaiting)
	f.RequireStoredDecision(t, revisionReceipt.ID, "pass")
}

func readSettlementCheckScope(t *testing.T, f testserver.TaskSettlementFixture, head string) workflowstore.PublishedPullChecks {
	t.Helper()
	var scope *workflowstore.PublishedPullChecks
	if err := f.Database.Pool.QueryRow(t.Context(), `select pull_checks from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, f.Issue.Key, apitest.SettlementRepo, head).Scan(&scope); err != nil ||
		scope == nil || scope.EventSeq <= 0 {
		t.Fatalf("the check set at %s has no published scope: %+v, %v", head, scope, err)
	}
	return *scope
}
