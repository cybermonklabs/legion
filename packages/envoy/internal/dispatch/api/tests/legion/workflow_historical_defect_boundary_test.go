//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestHistoricalUnattestedLaunchKeepsOnlyItsReceipt(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
	attempt := f.Take(t, "join", f.Team)
	oldWorker := f.Worker(t, "session-old-joiner")
	oldBinding := f.ConfirmAt(t, attempt, oldWorker, apitest.TaskWorkflowHead)
	path := "/runs/" + attempt
	apitest.WantStatus(t, "retire the first launch without a report", f.Call(t, http.MethodDelete,
		path+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)

	newWorker := f.Worker(t, "session-new-joiner")
	newBinding := uuid.NewString()
	apitest.WantStatus(t, "bind the second launch of the same attempt", f.Call(t, http.MethodPut, path+"/launches/2"+apitest.DurableReportBind, f.Daemon, report.Binding{
		TeamRun: f.Team, Session: newWorker.Token, AgentKey: newWorker.Token, BindingID: newBinding,
		Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: apitest.TaskWorkflowHead, ReadinessRevision: f.LaunchRevision(t, attempt),
	}), http.StatusOK)
	newReport := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the second launch's exact report",
		f.Serve(f.ReportRequest(t, attempt, newWorker, report.Submission{Launch: 2, BindingID: newBinding, Facts: report.Facts{
			Summary: "Joined the delivered work", Verdict: "pass", Commit: apitest.LifecycleNextHead,
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
		}}, uuid.NewString())), http.StatusOK))
	if newReport.ID == "" || newReport.Launch != 2 || newReport.Status != report.Accepted {
		t.Fatalf("second launch did not get an accepted receipt: %+v", newReport)
	}
	testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.LifecycleNextHead)
	before := f.Workflow(t)
	joined := apitest.TaskAttemptIn(t, before, attempt)
	if !joined.Delivered || joined.Report == nil || joined.Report.ID != newReport.ID || len(before.Defects) != 0 ||
		slices.ContainsFunc(joined.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attests }) {
		t.Fatalf("fixture needs a delivered second launch with no attestation or earlier defect: attempt=%+v defects=%+v", joined, before.Defects)
	}

	facts := report.Facts{Summary: "Failed while working on the earlier checkout", Verdict: "fail", Commit: apitest.TaskWorkflowHead}
	oldReport := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record failure using the retired launch's original credential and binding",
		f.Submit(t, attempt, oldBinding, oldWorker, facts), http.StatusOK))
	if oldReport.ID == "" || oldReport.ID == newReport.ID || oldReport.Status != report.Historical || oldReport.Launch != 1 || oldReport.Session != oldWorker.Token {
		t.Fatalf("late report did not retain the first launch identity: %+v", oldReport)
	}
	read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the exact historical receipt", f.Call(t,
		http.MethodGet, path+"/reports/"+oldReport.ID, oldWorker, nil), http.StatusOK))
	if read.ID != oldReport.ID || read.Status != report.Historical || !read.Facts.SameAs(facts) {
		t.Fatalf("historical read returned %+v, want receipt %s with the exact old failure", read, oldReport.ID)
	}
	retry := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the exact old failure", f.Submit(t, attempt, oldBinding, oldWorker, facts), http.StatusOK))
	if retry.ID != oldReport.ID || retry.Status != report.Historical {
		t.Fatalf("replay returned %+v, want the original historical receipt %s", retry, oldReport.ID)
	}
	changed := facts
	changed.Summary = "A different failure explanation for the earlier checkout"
	apitest.WantStatus(t, "refuse a changed failure explanation", f.Submit(t, attempt, oldBinding, oldWorker, changed), http.StatusConflict)
	after := f.Workflow(t)
	if current := apitest.TaskAttemptIn(t, after, attempt); !current.Delivered || current.Report == nil || current.Report.ID != newReport.ID {
		t.Fatalf("the late report replaced or undelivered the second launch's report: %+v", current)
	}
	if len(after.Defects) != 0 || len(after.FailureRounds) != 0 {
		t.Fatalf("unattested historical receipt %s affected delivered attempt %s: defects=%+v rounds=%+v", oldReport.ID, attempt, after.Defects, after.FailureRounds)
	}
}

// R34: a historical report of a cancelled attempt is history only, so a late failure records no
// defect on the delivered input it attests.
func TestRetiredAttestedReviewKeepsOnlyItsHistoricalReceipt(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
	producer := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-joiner")
	accepted := f.ReportFor(t, producer, f.ConfirmAt(t, producer, joiner, apitest.TaskWorkflowHead), joiner, report.Facts{
		Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-delivered-reviewer")
	binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	path := "/runs/" + review
	apitest.WantStatus(t, "retire the bound review before its report arrives", f.Call(t, http.MethodDelete,
		path+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
	testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
	before := f.Workflow(t)
	if !apitest.TaskAttemptIn(t, before, producer).Delivered || len(before.Defects) != 0 ||
		!slices.Equal(apitest.TaskAttemptIn(t, before, review).Inputs, []workflowstore.AttemptInput{{Attempt: producer, Attests: true}}) {
		t.Fatalf("fixture needs the review's exact attested delivered input and no earlier defect: %+v", before)
	}
	facts := report.Facts{Summary: "Review found a defect in the delivered work", Verdict: "fail", Commit: apitest.TaskWorkflowHead,
		Body: "{}", FailedTasks: []string{"join"}}
	late := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the original bound review's late failure",
		f.Submit(t, review, binding, reviewer, facts), http.StatusOK))
	if late.ID == "" || !late.ForLaunch(f.Issue.Key, review, 1, reviewer.Token) || late.Status != report.Historical || !late.Facts.SameAs(facts) {
		t.Fatalf("late review did not retain the signed historical receipt: %+v", late)
	}
	replay := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the signed historical report",
		f.Submit(t, review, binding, reviewer, facts), http.StatusOK))
	if replay.ID != late.ID || replay.Status != report.Historical || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay returned %+v, want the original historical receipt %s", replay, late.ID)
	}
	after := f.Workflow(t)
	if len(after.Defects) != 0 {
		t.Fatalf("retired review receipt %s opened defects on delivered %s: %+v", late.ID, producer, after.Defects)
	}
	if kept := apitest.TaskAttemptIn(t, after, producer); !kept.Delivered || kept.Report == nil || kept.Report.ID != accepted.ID ||
		apitest.TaskAttemptIn(t, after, review).Report != nil || len(after.FailureRounds) != 0 {
		t.Fatalf("late review replaced standing work or opened a failure round: %+v", after)
	}
}

func TestRetainedProductionLaunchReportsAsHistoryAfterVerifiedClose(t *testing.T) {
	t.Parallel()
	testRetainedProductionLaunchReports(t, true)
}

func TestRetainedProductionLaunchCanFinishBeforeVerifiedClose(t *testing.T) {
	t.Parallel()
	testRetainedProductionLaunchReports(t, false)
}

func testRetainedProductionLaunchReports(t *testing.T, afterClose bool) {
	t.Helper()
	f := deliverProductionInput(t, apitest.CloseDocumentCheck)
	merge := apitest.MergeCommit
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	workflow := f.Workflow(t)
	input := apitest.TaskSlotIn(t, workflow, "input")
	source := input.Attempt
	if row := apitest.TaskAttemptIn(t, workflow, source); !row.Delivered {
		t.Fatalf("the source attempt was not delivered: %+v", row)
	}
	key := "generated/production/1/" + input.Key
	check, binding := uuid.NewString(), uuid.NewString()
	tester := f.Worker(t, "session-historical-production-tester")
	apitest.SeedExec(t, f.Database, "restore a production slot saved before retirement", `insert into workflow_task_slots
		(issue_key, task_key, task_id, attempt, readiness_revision) values ($1, $2, $2, $3, 2)`, f.Issue.Key, key, check)
	apitest.SeedExec(t, f.Database, "restore its taken attempt", `insert into workflow_task_attempts
		(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		select issue_key, $3::uuid, $4, $4, team_run, team_project, plan_id, plan_version,
			task || jsonb_build_object('id', $4::text, 'block_id', $4::text, 'role', 'tester', 'type', 'production', 'merges', false)
		from workflow_task_attempts where issue_key = $1 and id = $2::uuid`, f.Issue.Key, source, check, key)
	apitest.SeedExec(t, f.Database, "restore its input edge", `insert into workflow_task_attempt_inputs
		(issue_key, attempt, input_attempt, attests) values ($1, $2, $3, false)`, f.Issue.Key, check, source)
	apitest.SeedExec(t, f.Database, "restore its confirmed launch", `insert into workflow_run_launches
		(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, durable_reports)
		values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, $3, $4, $3, $5, true)`,
		f.Issue.Key, check, tester.Token, binding, report.Placement{
			Workspace: "issue", PlaceKey: f.Issue.Key, Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: merge,
		})

	held := f.Workflow(t)
	if slot := apitest.TaskSlotIn(t, held, key); slot.Attempt != check || slot.Ready {
		t.Fatalf("the retained tester slot was lost or offered again: %+v", slot)
	}
	if row := apitest.TaskAttemptIn(t, held, check); row.Report != nil ||
		!slices.Equal(row.Inputs, []workflowstore.AttemptInput{{Attempt: source}}) ||
		row.LatestLaunch() == nil || row.LatestLaunch().Session != tester.Token {
		t.Fatalf("the retained tester attempt lost its launch or input: %+v", row)
	}
	apitest.WantStatus(t, "refuse another take of the retained slot", f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(key)+"/take",
		f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), 2)), http.StatusConflict)
	passAfterMerge(t, f, "d1", merge)
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	if !afterClose {
		facts := report.Facts{Summary: "Checked the delivered commit", Body: "{}", Verdict: "pass", Commit: apitest.TaskWorkflowHead}
		refused := apitest.WantStatus(t, "refuse a retained tester's report at the pull head", f.Submit(t, check, binding, tester, facts), http.StatusBadRequest)
		if !strings.Contains(refused.Body.String(), "must name its recorded merge commit "+merge) {
			t.Fatalf("the refusal does not name the retained launch's merge: %s", refused.Body)
		}
		facts.Commit = merge
		receipt := f.ReportFor(t, check, binding, tester, facts)
		row := apitest.TaskAttemptIn(t, f.Workflow(t), check)
		if !receipt.ForLaunch(f.Issue.Key, check, 1, tester.Token) || row.Report == nil || row.Report.ID != receipt.ID || !row.PassStands {
			t.Fatalf("the retained tester's report did not stand at its merge: %+v", row)
		}
		requireVerifiedCloseOnce(t, close)
		return
	}
	requireVerifiedCloseOnce(t, close)
	facts := report.Facts{Summary: "Production found a defect", Body: "{}", Verdict: "fail", Commit: apitest.TaskWorkflowHead}
	apitest.WantStatus(t, "refuse the retained launch's failure at the unmerged head", f.Submit(t, check, binding, tester, facts), http.StatusConflict)
	facts.Commit, facts.FailedTasks = apitest.MergeCommit, []string{"other"}
	apitest.WantStatus(t, "refuse the retained launch's failure for a different target", f.Submit(t, check, binding, tester, facts), http.StatusBadRequest)
	if rejected := f.Workflow(t); len(rejected.Defects) != 0 {
		t.Fatalf("refused submissions produced defects: %+v", rejected.Defects)
	}
	facts.FailedTasks = []string{"input"}
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retain the bound historical production failure",
		f.Submit(t, check, binding, tester, facts), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Historical || !receipt.ForLaunch(f.Issue.Key, check, 1, tester.Token) || !receipt.Facts.SameAs(facts) {
		t.Fatalf("missing exact historical receipt for the checked merge: %+v", receipt)
	}
	replay := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the bound historical production failure",
		f.Submit(t, check, binding, tester, facts), http.StatusOK))
	after := f.Workflow(t)
	if replay.ID != receipt.ID || len(after.Defects) != 0 || close.Events(t, "issue.closed") != 1 ||
		!apitest.TaskAttemptIn(t, after, source).Delivered || len(after.FailureRounds) != 0 {
		t.Fatalf("historical production failure did not stay history only beside the delivered source: receipt=%+v replay=%+v defects=%+v rounds=%+v",
			receipt, replay, after.Defects, after.FailureRounds)
	}
}
