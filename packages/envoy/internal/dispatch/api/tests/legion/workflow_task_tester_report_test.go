//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestCustomTesterWaitsForTheCheckAtItsBoundRevisionNotCI(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "probe", "type": "testing"},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-probe")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	proof := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	ci := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "no_result", CiCase: "not_completed", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof, ci)

	facts := report.Facts{Summary: "Functional evidence from the probe", Commit: apitest.LifecycleNextHead}
	apitest.WantStatus(t, "refuse a report on a different revision", f.Submit(t, attempt, binding, worker, facts), http.StatusConflict)
	facts.Commit = ""
	first := f.ReportFor(t, attempt, binding, worker, facts)
	f.RequireStoredDecision(t, first.ID, "waiting")
	if before := f.Workflow(t); apitest.TaskSlotIn(t, before, "next").Ready || len(before.FailureRounds) != 0 {
		t.Fatalf("a missing independent check changed readiness or opened a round: %+v", before)
	}

	yes := proof
	(*api.CheckStateAtStateForTest(&yes)), (*api.CheckStateAtReasonForTest(&yes)) = "yes", ""
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, proof, ci), taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, yes, ci))
	f.RequireStoredDecision(t, first.ID, "waiting")
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, yes, ci), taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, yes, ci))
	f.RequireStoredDecision(t, first.ID, "pass")
	if after := f.Workflow(t); !apitest.TaskSlotIn(t, after, "next").Ready || !apitest.TaskAttemptIn(t, after, attempt).PassStands {
		t.Fatalf("the check pass did not advance the task: %+v", after)
	}
	if replay := f.ReportFor(t, attempt, binding, worker, facts); replay.ID != first.ID || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay lost the first receipt or author evidence: first %+v, replay %+v", first, replay)
	}
}

func TestTaskTesterReportRequiresAnApplicableCheckSet(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	pass := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	const otherPull = 71
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, otherPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, otherPull, pass))
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Tested the bound pull request", Verdict: "pass", Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, pass))
	f.RequireStoredDecision(t, receipt.ID, "pass")
}

func TestTaskTesterWithoutPullUsesTheAttestedProducersChecks(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	const sibling = apitest.SettlementPull + 1
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, sibling, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.SeedExec(t, f.Database, "give the two pulls different check scopes", `
		update pull_request_heads set head_ref = case when number = $3 then 'original' else 'sibling' end
		where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key, apitest.SettlementPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, sibling)
	document := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("original-proof", apitest.CiCheckOrdinary+` branches="original"`, "Exercise the original work.")+"\n"+
			apitest.CheckStatesBlock("sibling-proof", apitest.CiCheckOrdinary+` branches="sibling"`, "Exercise the sibling work."))
	work := f.Take(t, "work", f.Team)
	producer := f.Worker(t, "session-attested-producer")
	f.ReportFor(t, work, f.ConfirmAt(t, work, producer, apitest.TaskWorkflowHead), producer, report.Facts{
		Summary: "Produced the original work", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	test := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-revision-only-tester")
	binding := f.ConfirmRevision(t, test, worker, apitest.TaskWorkflowHead)
	bound := apitest.TaskAttemptIn(t, f.Workflow(t), test)
	if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil ||
		launch.Placement.PullRequest != 0 || launch.Placement.Revision != apitest.TaskWorkflowHead ||
		len(bound.Inputs) != 1 || bound.Inputs[0] != (workflowstore.AttemptInput{Attempt: work, Attests: true}) {
		t.Fatalf("tester was not bound to the original work by revision and input: %+v", bound)
	}

	publish := func(original, other api.CheckStateAtForTest, includeOriginal bool) {
		t.Helper()
		set := *api.NewHeadStatesForTest(api.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: apitest.TaskWorkflowHead, VerificationVersion: 1,
			PullRequests: []int{sibling}, Checks: []string{"sibling-proof"}, States: []api.CheckStateAtForTest{other},
			PullChecks: []workflowstore.PullCheckScope{
				{Repository: apitest.SettlementRepo, Number: sibling, Branch: "sibling", Checks: []string{"sibling-proof"}},
			}})
		if includeOriginal {
			(*api.HeadStatesPullRequestsForTest(&set)) = append((*api.HeadStatesPullRequestsForTest(&set)), apitest.SettlementPull)
			(*api.HeadStatesChecksForTest(&set)) = append((*api.HeadStatesChecksForTest(&set)), "original-proof")
			(*api.HeadStatesStatesForTest(&set)) = append((*api.HeadStatesStatesForTest(&set)), original)
			(*api.HeadStatesPullChecksForTest(&set)) = append((*api.HeadStatesPullChecksForTest(&set)), workflowstore.PullCheckScope{
				Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, Branch: "original", Checks: []string{"original-proof"},
			})
		}
		if _, err := api.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
			*api.NewCheckStatesComputedForTest(api.CheckStatesComputedFieldsForTest{Artifact: &document.ID, PullScopeOwed: f.ScopeMarks(t), Heads: []api.HeadStatesForTest{set}})); err != nil {
			t.Fatal(err)
		}
	}
	original := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "original-proof", Version: 1, State: "no", Reason: "no_result"})
	other := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "sibling-proof", Version: 1, State: "no", Reason: "fail"})
	publish(original, other, false)
	// A tester of a pull's merge names the head it tested, as a launched tester's report does.
	receipt := f.ReportFor(t, test, binding, worker, report.Facts{Summary: "Reported the bound test", Verdict: "pass", Body: "{}", Commit: apitest.TaskWorkflowHead})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	publish(original, other, true)
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	if view := f.Workflow(t); len(view.FailureRounds) != 0 || apitest.TaskSlotIn(t, view, "work").Attempt != work {
		t.Fatalf("the sibling's failure returned the original work: %+v", view)
	}

	(*api.CheckStateAtStateForTest(&original)), (*api.CheckStateAtReasonForTest(&original)) = "yes", ""
	publish(original, other, true)
	f.RequireStoredDecision(t, receipt.ID, "pass")
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), test); got.Report == nil || got.Report.ID != receipt.ID ||
		!got.Report.ForLaunch(f.Issue.Key, test, 1, worker.Token) || !got.PassStands {
		t.Fatalf("the original check did not settle the bound tester's receipt: %+v", got)
	}

	(*api.CheckStateAtStateForTest(&original)), (*api.CheckStateAtReasonForTest(&original)) = "no", "fail"
	(*api.CheckStateAtStateForTest(&other)), (*api.CheckStateAtReasonForTest(&other)) = "yes", ""
	publish(original, other, true)
	f.RequireStoredDecision(t, receipt.ID, "fail")
	after := f.Workflow(t)
	next := apitest.TaskSlotIn(t, after, "work").Attempt
	returned := apitest.TaskAttemptIn(t, after, next)
	// R25: a failure round waits only for running checks that attest the same attempts. The tester
	// is the only one, so its failure finishes the round at once (FinishFailureRounds), and the
	// snapshot, which lists open rounds alone, holds none. The work's next attempt carries the
	// round's report as its findings, and the tester's own slot is not returned.
	if next == work || returned.Previous != work || !slices.Equal(returned.Findings, []string{receipt.ID}) ||
		len(after.FailureRounds) != 0 || apitest.TaskSlotIn(t, after, "test").Attempt != test {
		t.Fatalf("the original check did not return exactly the attested attempt %s: %+v", work, after)
	}
	var rounds int
	var failed, members []string
	var finished bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) over (), failed::text[], members::text[], finished_at is not null
		from workflow_task_failure_rounds where issue_key = $1`, f.Issue.Key).Scan(&rounds, &failed, &members, &finished); err != nil ||
		rounds != 1 || !finished || !slices.Equal(failed, []string{work}) || !slices.Equal(members, []string{test}) {
		t.Fatalf("the issue holds %d failure rounds, the first failing %v with members %v (finished=%t); want one finished round failing exactly %s, with the tester %s: %v",
			rounds, failed, members, finished, work, test, err)
	}
}

func TestHistoricalTesterWithoutATestedHeadKeepsNoOtherHeadsPass(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester", "workspace": "issue"})
	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "register the architect for an inconclusive report", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-headless-tester")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the issue workspace without inventing a tested head", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon,
		map[string]any{"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": apitest.SettlementRepo, "readiness_revision": f.LaunchRevision(t, attempt)}), http.StatusOK)
	var head string
	if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(placement->>'revision', '')
		from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, attempt).Scan(&head); err != nil || head != "" {
		t.Fatalf("the launch has tested head %q, want none (%v)", head, err)
	}
	apitest.WantStatus(t, "retire the headless launch", f.Call(t, http.MethodDelete, "/runs/"+attempt+"/launches/1", f.Daemon, nil), http.StatusOK)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})))
	before := f.Workflow(t)
	facts := report.Facts{Summary: "The finished launch supplied no tested revision", Verdict: "pass", Body: "{}"}
	first := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep the report without borrowing the unrelated head", f.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if first.ID == "" || first.Status != report.Historical {
		t.Fatalf("headless report receipt = %+v, want history", first)
	}
	replay := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the headless report", f.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
	after := f.Workflow(t)
	if !reflect.DeepEqual(replay, first) || !reflect.DeepEqual(after.Attempts, before.Attempts) ||
		len(after.Defects) != 0 || len(after.FailureRounds) != 0 {
		t.Fatalf("the headless report changed standing work: first %+v, replay %+v, before %+v, after %+v", first, replay, before, after)
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || !strings.Contains(notices[0].Body, first.ID) {
		t.Fatalf("headless report notices = %+v, want one notice to %s identifying receipt %s", notices, owner.Token, first.ID)
	}
}

// R7: when neither the report nor the task's launch gives a commit, Dispatch tells the owner once
// and the task stays in testing. Control: send no notice, or send one per replay.
func TestTaskTesterReportWithoutACommitTellsTheOwnerOnce(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester", "workspace": "issue"})
	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "register the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-headless-tester")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the issue workspace without a revision", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon,
		map[string]any{"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": apitest.SettlementRepo, "readiness_revision": f.LaunchRevision(t, attempt)}), http.StatusOK)
	facts := report.Facts{Summary: "Tested the issue workspace", Body: "{}"}
	first := f.ReportFor(t, attempt, binding, worker, facts)
	if replay := f.ReportFor(t, attempt, binding, worker, facts); replay.ID != first.ID {
		t.Fatalf("the replay answered receipt %s, want %s", replay.ID, first.ID)
	}
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.Decision != report.TaskWaiting || got.PassStands {
		t.Fatalf("the report without a commit decided %q (pass stands %t), want the task to stay in testing", got.Decision, got.PassStands)
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || !strings.Contains(notices[0].Body, first.ID) {
		t.Fatalf("notices = %+v, want one notice to %s naming receipt %s", notices, owner.Token, first.ID)
	}
}

// R7: a tester's report that waits on a check of a pull request that closes without a merge does
// not stay in testing for ever: the report ends and the architect is told once. The test does not
// run again on the same closed work, and if the pull request reopens its checks decide the report.
// Control: keep the report waiting, and nothing changes.
func TestTaskTesterReportEndsWhenItsPullClosesWithoutAMerge(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "register the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	pending := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, pending)
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Ran the checks", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "closed", f.Issue.Key)
	// The publisher reads no check set for a closed pull request, so the head's set is dropped.
	for range 2 {
		if _, err := api.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0, *api.NewCheckStatesComputedForTest(
			api.CheckStatesComputedFieldsForTest{Artifact: &f.Issue.Document, PullScopeOwed: f.ScopeMarks(t)})); err != nil {
			t.Fatal(err)
		}
	}
	after := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, after, attempt); got.Decision == report.TaskWaiting || got.PassStands || apitest.TaskSlotIn(t, after, "test").Ready {
		t.Fatalf("after its pull request closed unmerged the report decided %q (pass stands %t, slot ready %t), want it ended and the task not ready on the same inputs",
			got.Decision, got.PassStands, apitest.TaskSlotIn(t, after, "test").Ready)
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || !strings.Contains(notices[0].Body, receipt.ID) {
		t.Fatalf("notices = %+v, want one notice to %s naming receipt %s", notices, owner.Token, receipt.ID)
	}
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 2}))
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !got.PassStands {
		t.Fatalf("after the pull request reopened with its check passed the report decided %q, want its pass to stand", got.Decision)
	}
	if notices := taskNoticeDeliveries(t, f); len(notices) != 1 {
		t.Fatalf("notices after the reopen = %+v, want still the one notice", notices)
	}
}

// R34: the report of a retired launch is history only. A failure at a merged input records no
// defect, the same as a failure at an unmerged one.
func TestTaskTesterHistoricalReportTakesOnlyItsBoundRevisionOnce(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		state, reason, ci     string
		merged, tell, missing bool
	}{
		{name: "pass", state: "yes", merged: true},
		{name: "merged failure", state: "no", reason: "fail", merged: true},
		{name: "CI-only failure does not become a tester defect", state: "no", reason: "fail", ci: "failure", merged: true},
		{name: "unmerged failure", state: "no", reason: "fail"},
		{name: "CI still running does not make a tester report indecisive", state: "no", reason: "no_result", ci: "not_completed", merged: true},
		{name: "missing independent result", state: "no", reason: "no_result", merged: true, tell: true},
		{name: "one missing result alongside an independent failure", state: "no", reason: "fail", merged: true, tell: true, missing: true},
		{name: "missing check set", merged: true, tell: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
				map[string]any{"id": "late", "role": "tester", "attests": []string{"join"}},
				map[string]any{"id": "current", "role": "tester"})
			owner := f.Worker(t, "session-architect")
			apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
				map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
			producer := f.Take(t, "join", f.Team)
			f.ReportJoin(t, producer, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			late := f.Take(t, "late", f.Team)
			worker := f.Worker(t, "session-tester")
			binding := f.ConfirmRevision(t, late, worker, apitest.TaskWorkflowHead)
			apitest.WantStatus(t, "retire the tester's report launch", f.Call(t, http.MethodDelete, "/runs/"+late+"/launches/1", f.Daemon, nil), http.StatusOK)

			if tc.merged {
				testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
			} else {
				apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
			}
			if got := apitest.TaskAttemptIn(t, f.Workflow(t), producer).Delivered; got != tc.merged {
				t.Fatalf("fixture delivery is %t, want %t", got, tc.merged)
			}
			otherHead := taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1}))
			heads := []api.HeadStatesForTest{otherHead}
			if tc.state != "" {
				tested := taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull,
					*api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: tc.state, Reason: tc.reason, CiCase: tc.ci, Version: 1}))
				if tc.missing {
					(*api.HeadStatesChecksForTest(&tested)) = append((*api.HeadStatesChecksForTest(&tested)), "another-proof")
				}
				heads = append(heads, tested)
			}
			publishTesterHeads(t, f, heads...)
			current := f.Take(t, "current", f.Team)
			before := f.Workflow(t)
			facts := report.Facts{Summary: "Evidence delivered after retirement", Verdict: "pass", Body: "{}"}
			if tc.name == "pass" {
				facts.Commit = apitest.TaskWorkflowHead
				facts.Verdict, facts.FailedTasks = "fail", []string{"join"}
			}
			first := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the bound late tester evidence", f.Submit(t, late, binding, worker, facts), http.StatusOK))
			if first.ID == "" || first.Status != report.Historical || !first.ForLaunch(f.Issue.Key, late, 1, worker.Token) || !first.Facts.SameAs(facts) {
				t.Fatalf("historical receipt lost the report facts: %+v", first)
			}
			check := func(compareReadiness bool) {
				t.Helper()
				after := f.Workflow(t)
				if !reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.FailureRounds, before.FailureRounds) ||
					compareReadiness && !reflect.DeepEqual(after.Tasks, before.Tasks) {
					t.Fatalf("history changed task %s or failure rounds: before %+v, after %+v", current, before, after)
				}
				if len(after.Defects) != 0 {
					t.Fatalf("history receipt %s added defects %+v, want none on %s", first.ID, after.Defects, producer)
				}
				notices := taskNoticeDeliveries(t, f)
				if tc.tell {
					if len(notices) != 1 || notices[0].Target != "session:"+owner.Token ||
						!strings.Contains(notices[0].Body, first.ID) || !strings.Contains(notices[0].Body, apitest.TaskWorkflowHead) {
						t.Fatalf("inconclusive history owed %+v, want one owner message identifying %s at %s", notices, first.ID, apitest.TaskWorkflowHead)
					}
				} else if len(notices) != 0 {
					t.Fatalf("conclusive history owed an unexpected owner message: %+v", notices)
				}
			}
			check(true)
			replayed := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "resend historical evidence", f.Submit(t, late, binding, worker, facts), http.StatusOK))
			if !reflect.DeepEqual(first, replayed) {
				t.Fatalf("historical resend changed the first receipt: %+v, want %+v", replayed, first)
			}
			read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "reload the exact historical receipt", f.Call(t, http.MethodGet, "/runs/"+late+"/reports/"+first.ID, worker, nil), http.StatusOK))
			if !reflect.DeepEqual(first, read) {
				t.Fatalf("historical reload changed the first receipt: %+v, want %+v", read, first)
			}
			publishTesterHeads(t, f, otherHead, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
			check(false)
		})
	}
}

func TestTaskTesterHistoricalReportDoesNotSettleAnotherReportAtTheSameHead(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "late", "role": "tester"}, map[string]any{"id": "current", "role": "tester"})
	late := f.Take(t, "late", f.Team)
	current := f.Take(t, "current", f.Team)
	worker := f.Worker(t, "session-tester")
	lateBinding := f.ConfirmAt(t, late, worker, apitest.TaskWorkflowHead)
	currentBinding := f.ConfirmAt(t, current, worker, apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "retire the late launch", f.Call(t, http.MethodDelete, "/runs/"+late+"/launches/1", f.Daemon, nil), http.StatusOK)
	proof := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "Test evidence", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	standing := f.ReportFor(t, current, currentBinding, worker, facts)
	f.RequireStoredDecision(t, standing.ID, "waiting")
	tag, err := f.Database.Pool.Exec(t.Context(), `update check_states set state = 'yes', reason = ''
		where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'proof' and event_seq > 0`,
		f.Issue.Key, apitest.SettlementRepo, apitest.TaskWorkflowHead)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the exact stored check state before settlement: %s, %v", tag, err)
	}
	result := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "take the late report on the same head",
		f.Submit(t, late, lateBinding, worker, facts), http.StatusOK))
	if result.Status != report.Historical || result.ID == "" || result.ID == standing.ID {
		t.Fatalf("got %+v, want a separate historical receipt beside %s", result, standing.ID)
	}
	f.RequireStoredDecision(t, standing.ID, "waiting")
	(*api.CheckStateAtStateForTest(&proof)), (*api.CheckStateAtReasonForTest(&proof)), (*api.CheckStateAtRolesForTest(&proof)) = "yes", "", []string{"tester"}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	f.RequireStoredDecision(t, standing.ID, "pass")
}

func TestTaskTesterMergedFailureSurvivesReload(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
	producer := f.Take(t, "join", f.Team)
	f.ReportJoin(t, producer, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	proof := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "The tester's own findings", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	receipt := f.ReportFor(t, attempt, binding, worker, facts)
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
	(*api.CheckStateAtReasonForTest(&proof)) = "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	replay := f.ReportFor(t, attempt, binding, worker, facts)
	if replay.ID != receipt.ID || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay = %+v, want original tester evidence %+v", replay, receipt)
	}
	after := f.Workflow(t)
	if !apitest.TaskAttemptIn(t, after, attempt).PassStands || !apitest.TaskAttemptIn(t, after, producer).Delivered ||
		len(after.Defects) != 1 || after.Defects[0] != (workflowstore.TaskDefect{Attempt: producer, Receipt: receipt.ID}) ||
		len(after.FailureRounds) != 0 || apitest.TaskSlotIn(t, after, "join").Attempt != producer {
		t.Fatalf("failure on merged work did not leave one defect and the original standing attempts: %+v", after)
	}
}

func TestTaskTesterImportedSerialLessVerdictKeepsItsDisposition(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Settler: api.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})}
	worker := f.Worker(t, "session-imported-tester")
	importID, planID, attempt, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	facts := report.Facts{Summary: "A test that completed before cutover", Verdict: "pass", Commit: apitest.TaskWorkflowHead}
	old := report.Receipt{ID: uuid.NewString(), Issue: f.Issue.Key, Run: attempt, Launch: 1,
		Session: worker.Token, Status: report.Applied, Facts: facts}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "test", "role": "tester"}}},
		"attempts": []map[string]any{{"id": attempt, "task": "test", "team_run": uuid.NewString(), "current": true,
			"report": old, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": report.Placement{Workspace: "issue", PlaceKey: "default/test", Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead}}}}},
	}
	apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, body), importID, planID, 1)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1}))
	requireImportedTaskReportReplay(t, f.TaskWorkflowRig, binding, worker, old)
	current := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if !current.PassStands || current.CheckSerial != 0 || current.Report == nil || current.Report.ID != old.ID {
		t.Fatalf("imported tester's serial-less decision was replaced: original %+v, attempt %+v", old, current)
	}
}

func TestTaskTesterReportReturnsOnlyItsNamedInputAfterFailure(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}})
	producer := f.Worker(t, "session-implementer")
	left := f.Take(t, "left", f.Team)
	f.ReportFor(t, left, f.ConfirmAt(t, left, producer, apitest.TaskWorkflowHead), producer,
		report.Facts{Summary: "Left input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	right := f.Take(t, "right", f.Team)
	f.ReportFor(t, right, f.ConfirmAt(t, right, producer, apitest.TaskWorkflowHead), producer,
		report.Facts{Summary: "Right input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	proof := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "Named evidence for the left input", Commit: apitest.TaskWorkflowHead, Verdict: "pass",
		FailedTasks: []string{"left"}, Body: "{}"}
	first := f.ReportFor(t, attempt, binding, tester, facts)
	f.RequireStoredDecision(t, first.ID, "waiting")
	if before := f.Workflow(t); apitest.TaskSlotIn(t, before, "left").Attempt != left || apitest.TaskSlotIn(t, before, "right").Attempt != right {
		t.Fatalf("a pending test returned named work: %+v", before.Tasks)
	}
	(*api.CheckStateAtReasonForTest(&proof)) = "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	f.RequireStoredDecision(t, first.ID, "fail")
	after := f.Workflow(t)
	next := apitest.TaskSlotIn(t, after, "left").Attempt
	if next == left || apitest.TaskAttemptIn(t, after, next).Previous != left || apitest.TaskSlotIn(t, after, "right").Attempt != right || len(after.Defects) != 0 {
		t.Fatalf("failure did not reopen only the named input %s: %+v", left, after)
	}
	if replay := f.ReportFor(t, attempt, binding, tester, facts); replay.ID != first.ID ||
		apitest.TaskSlotIn(t, f.Workflow(t), "left").Attempt != next {
		t.Fatalf("resend created another transition for %s: first %s, replay %+v", next, first.ID, replay)
	}
}

// R24: a test of several inputs whose report names no failed task fails the input whose own pull
// request holds the failed check, also when the checks fail after the report. Control: require
// failed_tasks at every failure of several targets, and the report stays undecided.
func TestTaskTesterFailureReturnsTheInputWhosePullHoldsTheFailedCheck(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}})
	const leftPull, rightPull = apitest.SettlementPull, apitest.SettlementPull + 1
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, rightPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.SeedExec(t, f.Database, "give each input's pull its own branch", `
		update pull_request_heads set head_ref = case when number = $3 then 'left' else 'right' end
		where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key, leftPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, leftPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, rightPull)
	document := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("left-proof", apitest.CiCheckOrdinary+` branches="left"`, "Exercise the left work.")+"\n"+
			apitest.CheckStatesBlock("right-proof", apitest.CiCheckOrdinary+` branches="right"`, "Exercise the right work."))
	producer := f.Worker(t, "session-implementer")
	inputs := map[string]string{}
	for task, pull := range map[string]int{"left": leftPull, "right": rightPull} {
		input := f.Take(t, task, f.Team)
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the "+task+" input on its own pull request", f.Call(t, http.MethodPut, "/runs/"+input+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": producer.Token, "binding_id": binding, "agent_key": producer.Token,
			"repository": apitest.SettlementRepo, "pull_request": pull, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, input),
		}), http.StatusOK)
		f.ReportFor(t, input, binding, producer, report.Facts{Summary: "Produced the " + task + " work", Commit: apitest.TaskWorkflowHead, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull}})
		inputs[task] = input
	}
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmRevision(t, test, tester, apitest.TaskWorkflowHead)
	publish := func(left, right api.CheckStateAtForTest) {
		t.Helper()
		set := *api.NewHeadStatesForTest(api.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: apitest.TaskWorkflowHead, VerificationVersion: 1,
			PullRequests: []int{leftPull, rightPull}, Checks: []string{"left-proof", "right-proof"}, States: []api.CheckStateAtForTest{left, right},
			PullChecks: []workflowstore.PullCheckScope{
				{Repository: apitest.SettlementRepo, Number: leftPull, Branch: "left", Checks: []string{"left-proof"}},
				{Repository: apitest.SettlementRepo, Number: rightPull, Branch: "right", Checks: []string{"right-proof"}},
			}})
		if _, err := api.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
			*api.NewCheckStatesComputedForTest(api.CheckStatesComputedFieldsForTest{Artifact: &document.ID, PullScopeOwed: f.ScopeMarks(t), Heads: []api.HeadStatesForTest{set}})); err != nil {
			t.Fatal(err)
		}
	}
	left := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "left-proof", Version: 1, State: "no", Reason: "no_result"})
	right := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "right-proof", Version: 1, State: "yes"})
	publish(left, right)
	receipt := f.ReportFor(t, test, binding, tester, report.Facts{Summary: "Ran both inputs", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	(*api.CheckStateAtReasonForTest(&left)) = "fail"
	publish(left, right)
	f.RequireStoredDecision(t, receipt.ID, "fail")
	after := f.Workflow(t)
	next := apitest.TaskSlotIn(t, after, "left").Attempt
	if next == inputs["left"] || apitest.TaskAttemptIn(t, after, next).Previous != inputs["left"] ||
		apitest.TaskSlotIn(t, after, "right").Attempt != inputs["right"] {
		t.Fatalf("the left check's failure did not return only the left input %s: %+v", inputs["left"], after.Tasks)
	}
}

// R24: inputs that share one pull request share its checks, so a failed check there fails each of
// them, and the report needs no failed_tasks. Control: trace a failure only to a pull request of
// exactly one input, and the report is refused for want of failed_tasks.
func TestTaskTesterFailureOnASharedPullFailsEachInputOnIt(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}})
	producer := f.Worker(t, "session-implementer")
	inputs := map[string]string{}
	for _, task := range []string{"left", "right"} {
		input := f.Take(t, task, f.Team)
		f.ReportFor(t, input, f.ConfirmAt(t, input, producer, apitest.TaskWorkflowHead), producer,
			report.Facts{Summary: "Input " + task, Commit: apitest.TaskWorkflowHead, Body: "{}"})
		inputs[task] = input
	}
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{
		Check: "proof", State: "no", Reason: "fail", Version: 1}))
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Ran the shared pull request", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "fail")
	requireInputsReturned(t, f, inputs)
}

// R24: when the checks of a test of several inputs cannot show which input a failure belongs to,
// Dispatch refuses a report that names no failed task and asks for failed_tasks, also while the
// checks wait. A check that fails after such a report passed fails every input, since the checks
// cannot tell them apart. Control: accept the waiting report, or leave the later failure
// undecided, and the report is never decided.
func TestTaskTesterReportWithUntracedChecksMustNameItsFailedTasks(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}})
	producer := f.Worker(t, "session-implementer")
	inputs := map[string]string{}
	for task, pull := range map[string]int{"left": apitest.SettlementPull + 1, "right": apitest.SettlementPull + 2} {
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, pull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
		apitest.SeedExec(t, f.Database, "give the "+task+" pull request its own branch",
			`update pull_request_heads set head_ref = $4 where repo = $1 and issue_key = $2 and number = $3`, apitest.SettlementRepo, f.Issue.Key, pull, task)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, pull)
		input := f.Take(t, task, f.Team)
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the "+task+" input on its own pull request", f.Call(t, http.MethodPut, "/runs/"+input+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": producer.Token, "binding_id": binding, "agent_key": producer.Token,
			"repository": apitest.SettlementRepo, "pull_request": pull, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, input),
		}), http.StatusOK)
		f.ReportFor(t, input, binding, producer, report.Facts{Summary: "Produced the " + task + " work", Commit: apitest.TaskWorkflowHead, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull}})
		inputs[task] = input
	}
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	proof := func(state, reason string) api.CheckStateAtForTest {
		return *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: state, Reason: reason, Version: 1})
	}
	facts := report.Facts{Summary: "Ran the test's own pull request", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	for _, reason := range []string{"no_result", "fail"} {
		f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof("no", reason))
		apitest.RequireRefusedNaming(t, "a report with the check "+reason+" and no failed_tasks", f.Submit(t, attempt, binding, tester, facts),
			http.StatusBadRequest, "RUN_REPORT_INPUT", "failed_tasks")
	}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof("yes", ""))
	receipt := f.ReportFor(t, attempt, binding, tester, facts)
	f.RequireStoredDecision(t, receipt.ID, "pass")
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof("no", "fail"))
	f.RequireStoredDecision(t, receipt.ID, "fail")
	requireInputsReturned(t, f, inputs)
}

func requireInputsReturned(t *testing.T, f testserver.TaskSettlementFixture, inputs map[string]string) {
	t.Helper()
	after := f.Workflow(t)
	for task, input := range inputs {
		if next := apitest.TaskSlotIn(t, after, task).Attempt; next == input || apitest.TaskAttemptIn(t, after, next).Previous != input {
			t.Fatalf("the failure did not return the %s input %s: %+v", task, input, after.Tasks)
		}
	}
}

// R7 and v-testing-no-single-verdict: the recorded checks decide a tester's report whatever verdict it
// states, and the answer to a report that states one tells the tester that Dispatch did not use it.
// Control: obey a tester's fail without reading the checks, and the fail against passing checks fails
// the task; drop the sentence from the answer, and the tester is not told.
func TestTaskTesterVerdictDoesNotDecideAgainstTheChecks(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, state, reason, want string
	}{
		{name: "fail against passing checks", verdict: "fail", state: "yes", want: "pass"},
		{name: "pass against failing checks", verdict: "pass", state: "no", reason: "fail", want: "fail"},
		{name: "no verdict", state: "yes", want: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"},
				map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
			attempt := f.Take(t, "test", f.Team)
			worker := f.Worker(t, "session-tester")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			f.PublishAt(t, apitest.TaskWorkflowHead, nil, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{
				Check: "proof", State: tc.state, Reason: tc.reason, Version: 1}))
			facts := report.Facts{Summary: "Ran the checks", Verdict: tc.verdict, Body: "{}"}
			first := apitest.WantStatus(t, "record the tester's report", f.Submit(t, attempt, binding, worker, facts), http.StatusOK)
			receipt := apitest.DecodeBody[report.Receipt](t, first)
			f.RequireStoredDecision(t, receipt.ID, tc.want)
			after := f.Workflow(t)
			if ready := apitest.TaskSlotIn(t, after, "next").Ready; ready != (tc.want == "pass") {
				t.Fatalf("the dependent is ready=%t after a %s decision: %+v", ready, tc.want, after.Tasks)
			}
			if returned := apitest.TaskSlotIn(t, after, "test").Attempt != attempt; returned != (tc.want == "fail") {
				t.Fatalf("the tester's task returned=%t after a %s decision: %+v", returned, tc.want, after.Tasks)
			}
			want := ""
			if tc.verdict != "" {
				want = "Dispatch did not use your verdict; the recorded checks decide."
			}
			replay := apitest.WantStatus(t, "send the same report again", f.Submit(t, attempt, binding, worker, facts), http.StatusOK)
			read := apitest.WantStatus(t, "read the receipt", f.Call(t, http.MethodGet, "/runs/"+attempt+"/reports/"+receipt.ID, worker, nil), http.StatusOK)
			for _, answer := range []*httptest.ResponseRecorder{first, replay, read} {
				if got, _ := apitest.DecodeBody[map[string]any](t, answer)["notice"].(string); got != want {
					t.Fatalf("the answer %s tells the tester %q, want %q", answer.Body, got, want)
				}
			}
		})
	}
}

// R7 and v-testing-all-applicable: a report that omits the commit is judged at the head of the task's own
// pull request when the tester reports completion, and a later push does not move it; a report that
// names the authorized commit stays at that commit. Control: judge an omitted commit at the launch
// revision, or at the head after a later push, and the decision follows the wrong head's checks.
func TestTaskTesterReportIsJudgedAtTheCommitItNamesOrThePullHeadAtCompletion(t *testing.T) {
	const later = apitest.NewHeadCommit
	for _, tc := range []struct {
		name, commit, want, tested string
	}{
		{name: "omitted commit", want: "pass", tested: apitest.LifecycleNextHead},
		{name: "authorized launch commit", commit: apitest.TaskWorkflowHead, want: "fail", tested: apitest.TaskWorkflowHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"},
				map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
			attempt := f.Take(t, "test", f.Team)
			worker := f.Worker(t, "session-tester")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			pass := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
			fail := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
			publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, fail),
				taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, pass))
			receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Ran the checks", Commit: tc.commit, Body: "{}"})
			f.RequireStoredDecision(t, receipt.ID, tc.want)
			if got := testerAttemptView(t, f, attempt).TestedCommit; got != tc.tested {
				t.Fatalf("the attempt shows tested commit %q, want %q", got, tc.tested)
			}

			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, later, "open", f.Issue.Key)
			publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, fail),
				taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, pass),
				taskTesterHead(later, apitest.SettlementPull, fail))
			f.RequireStoredDecision(t, receipt.ID, tc.want)
			if ready := apitest.TaskSlotIn(t, f.Workflow(t), "next").Ready; ready != (tc.want == "pass") {
				t.Fatalf("after a later push the dependent is ready=%t, want the %s decision kept", ready, tc.want)
			}
		})
	}
}

// R7: a tester's pass that names no commit stands on the commit Dispatch tested, so the merge of
// that work can count it. Control: require the commit named in the report, and the pass of a
// separately merged input's test never stands.
func TestTaskTesterPassWithoutACommitStandsOnTheTestedCommit(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
	source := f.Take(t, "join", f.Team)
	f.ReportJoin(t, source, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "functional-proof", State: "yes", Version: 1}))
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Ran the checks", Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "pass")
	if a := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !a.PassStands || a.TestedCommit != apitest.TaskWorkflowHead {
		t.Fatalf("the pass of a report without a commit does not stand on the tested commit: %+v", a)
	}
}

// R7 and v-testing-all-applicable: while an applicable check has no decisive state the task stays in
// testing, even though other checks failed; once the states decide, the failure names every applicable
// non-CI check that did not pass at the tested commit, and no other check. Control: fail at the first
// failed check, or name only it, or include the passing or CI check.
func TestTaskTesterFailureNamesEveryApplicableCheckThatDidNotPass(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	states := []api.CheckStateAtForTest{
		*api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "a-proof", State: "no", Reason: "fail", Version: 1}),
		*api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "b-proof", State: "yes", Version: 1}),
		*api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "c-proof", State: "no", Reason: "fail", Version: 1}),
		*api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "d-proof", State: "no", Reason: "no_result", Version: 1}),
		*api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1}),
	}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, states...)
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Ran the checks", Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	(*api.CheckStateAtStateForTest(&states[3])), (*api.CheckStateAtReasonForTest(&states[3])) = "yes", ""
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, states...)
	f.RequireStoredDecision(t, receipt.ID, "fail")
	if got := testerAttemptView(t, f, attempt).ChecksNotPassed; !slices.Equal(got, []string{"a-proof", "c-proof"}) {
		t.Fatalf("the failure names checks %v, want a-proof and c-proof", got)
	}
}

// R24 and v-testing-all-applicable: Dispatch refuses a failed_tasks entry that names no attested input,
// also while the checks have not decided, and a positional return. Control: validate the names only at a
// failure, and a report accepted while the checks wait names a task outside the attestation.
func TestTaskTesterReportRefusesAFailedTaskOutsideItsAttestation(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "other", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left"}, "needs": []string{"other"}})
	producer := f.Worker(t, "session-implementer")
	for _, task := range []string{"left", "other"} {
		input := f.Take(t, task, f.Team)
		f.ReportFor(t, input, f.ConfirmAt(t, input, producer, apitest.TaskWorkflowHead), producer,
			report.Facts{Summary: "Input " + task, Commit: apitest.TaskWorkflowHead, Body: "{}"})
	}
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{
		Check: "proof", State: "no", Reason: "no_result", Version: 1}))
	returnTo := 1
	for _, facts := range []report.Facts{
		{Summary: "Names a task it does not attest", FailedTasks: []string{"other"}, Body: "{}"},
		{Summary: "Fails a task it does not attest", Verdict: "fail", FailedTasks: []string{"other"}, Body: "{}"},
		{Summary: "Returns by position", Verdict: "fail", ReturnTo: &returnTo, Body: "{}"},
	} {
		apitest.RequireRefused(t, f.Submit(t, attempt, binding, tester, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
	}
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.Report != nil {
		t.Fatalf("a refused report left receipt %+v", got.Report)
	}
}

type testerAttempt struct {
	ID              string   `json:"id"`
	TestedCommit    string   `json:"tested_commit"`
	ChecksNotPassed []string `json:"checks_not_passed"`
}

func testerAttemptView(t *testing.T, f testserver.TaskSettlementFixture, attempt string) testerAttempt {
	t.Helper()
	view := apitest.DecodeBody[struct {
		Attempts []testerAttempt `json:"attempts"`
	}](t, apitest.WantStatus(t, "read the task workflow", f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	for _, a := range view.Attempts {
		if a.ID == attempt {
			return a
		}
	}
	t.Fatalf("the workflow holds no attempt %s", attempt)
	return testerAttempt{}
}

func taskTesterHead(head string, pull int, states ...api.CheckStateAtForTest) api.HeadStatesForTest {
	set := *api.NewHeadStatesForTest(api.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: head, PullRequests: []int{pull}, States: states})
	for _, state := range states {
		(*api.HeadStatesChecksForTest(&set)) = append((*api.HeadStatesChecksForTest(&set)), (*api.CheckStateAtCheckForTest(&state)))
	}
	return set
}

func publishTesterHeads(t *testing.T, f testserver.TaskSettlementFixture, heads ...api.HeadStatesForTest) {
	t.Helper()
	if _, err := api.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
		*api.NewCheckStatesComputedForTest(api.CheckStatesComputedFieldsForTest{Artifact: &f.Issue.Document, PullScopeOwed: f.ScopeMarks(t), Heads: heads})); err != nil {
		t.Fatal(err)
	}
}
