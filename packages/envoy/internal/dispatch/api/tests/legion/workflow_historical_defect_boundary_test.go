//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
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

func TestHistoricalGeneratedProductionFailureUsesItsProtectedMerge(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	apitest.WantStatus(t, "select a generated production check", f.Call(t, http.MethodPut,
		"/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": "tester",
			"tasks": []map[string]any{{"id": "source", "role": "implementer", "merges": true}},
		}), http.StatusOK)
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.SeedExec(t, f.Database, "the source pull's complete issue attribution",
		`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	source := f.Take(t, "source", f.Team)
	producer := f.Worker(t, "session-historical-production-source")
	f.ReportFor(t, source, f.Confirm(t, source, f.Team, producer), producer, report.Facts{
		Summary: "Published work", Body: "{}", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
	listAfterMergeCheck(t, f)
	before := f.Workflow(t)
	slotIndex := slices.IndexFunc(before.Tasks, func(slot workflowstore.TaskSlot) bool {
		return slot.Role == "tester" && slot.Serves != nil
	})
	if slotIndex < 0 || !before.Tasks[slotIndex].Ready || !apitest.TaskAttemptIn(t, before, source).Delivered {
		t.Fatalf("the source has no generated duty on its protected merge: %+v", before)
	}
	check := testserver.TakeGeneratedRolesTask(t, f, before.Tasks[slotIndex])
	if inputs := apitest.TaskAttemptIn(t, f.Workflow(t), check).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: source}}) {
		t.Fatalf("generated production custody had inputs %+v, want its non-attesting delivered source", inputs)
	}
	tester := f.Worker(t, "session-historical-production-tester")
	binding := uuid.NewString()
	path := "/runs/" + check + "/launches/1"
	apitest.WantStatus(t, "confirm the production launch on the recorded merge", f.Call(t, http.MethodPut, path+apitest.DurableReportBind, f.Daemon, report.Binding{
		TeamRun: f.Team, Session: tester.Token, AgentKey: tester.Token, BindingID: binding,
		Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: apitest.MergeCommit, ReadinessRevision: f.LaunchRevision(t, check),
	}), http.StatusOK)
	apitest.WantStatus(t, "retire the bound production launch", f.Call(t, http.MethodDelete, path+"?cancel=true", f.Daemon, nil), http.StatusOK)
	facts := report.Facts{Summary: "Production found a defect", Body: "{}", Verdict: "fail", Commit: apitest.TaskWorkflowHead}
	apitest.WantStatus(t, "refuse a retired launch's failure at the unmerged head", f.Submit(t, check, binding, tester, facts), http.StatusConflict)
	facts.Commit, facts.FailedTasks = apitest.MergeCommit, []string{"other"}
	apitest.WantStatus(t, "refuse a retired launch's failure for a different target", f.Submit(t, check, binding, tester, facts), http.StatusBadRequest)
	if rejected := f.Workflow(t); len(rejected.Defects) != 0 {
		t.Fatalf("refused submissions produced defects: %+v", rejected.Defects)
	}
	facts.FailedTasks = []string{"source"}
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retain the bound historical production failure",
		f.Submit(t, check, binding, tester, facts), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Historical || !receipt.ForLaunch(f.Issue.Key, check, 1, tester.Token) || !receipt.Facts.SameAs(facts) {
		t.Fatalf("missing exact historical receipt for the checked merge: %+v", receipt)
	}
	replay := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the bound historical production failure",
		f.Submit(t, check, binding, tester, facts), http.StatusOK))
	after := f.Workflow(t)
	if replay.ID != receipt.ID || len(after.Defects) != 0 ||
		!apitest.TaskAttemptIn(t, after, source).Delivered || len(after.FailureRounds) != 0 {
		t.Fatalf("historical production failure did not stay history only beside the delivered source: receipt=%+v replay=%+v defects=%+v rounds=%+v",
			receipt, replay, after.Defects, after.FailureRounds)
	}
}
