package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func recordHistoricalDefectTestDelivery(t *testing.T, f taskSettlementFixture, head string) {
	t.Helper()
	seedExec(t, f.database, "the default branch of the delivered pull",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		 values ($1, 'main', $2, '{}', now()) on conflict (repo) do nothing`, settlementRepo, taskWorkflowHead)
	writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, head, f.issue.Key, "main", mergeCommit)
	seedExec(t, f.database, "the pull's complete issue attribution",
		`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, settlementRepo, settlementPull)
}

func TestHistoricalUnattestedLaunchKeepsOnlyItsReceipt(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask())
	attempt := f.take(t, "join", f.team)
	oldWorker := f.worker(t, "session-old-joiner")
	oldBinding := f.confirmAt(t, attempt, oldWorker, taskWorkflowHead)
	path := "/runs/" + attempt
	wantStatus(t, "retire the first launch without a report", f.call(t, http.MethodDelete,
		path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)

	newWorker := f.worker(t, "session-new-joiner")
	newBinding := uuid.NewString()
	wantStatus(t, "bind the second launch of the same attempt", f.call(t, http.MethodPut, path+"/launches/2", f.daemon, report.Binding{
		TeamRun: f.team, Session: newWorker.Token, AgentKey: newWorker.Token, BindingID: newBinding,
		Repository: settlementRepo, PullRequest: settlementPull, Revision: taskWorkflowHead, ReadinessRevision: f.launchRevision(t, attempt),
	}), http.StatusOK)
	newReport := decodeBody[report.Receipt](t, wantStatus(t, "accept the second launch's exact report",
		f.call(t, http.MethodPut, path+"/report", newWorker, report.Submission{Launch: 2, BindingID: newBinding, Facts: report.Facts{
			Summary: "Joined the delivered work", Verdict: "pass", Commit: lifecycleNextHead,
			PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
		}}), http.StatusOK))
	if newReport.ID == "" || newReport.Launch != 2 || newReport.Status != report.Accepted {
		t.Fatalf("second launch did not get an accepted receipt: %+v", newReport)
	}
	recordHistoricalDefectTestDelivery(t, f, lifecycleNextHead)
	before := f.workflow(t)
	joined := taskAttemptIn(t, before, attempt)
	if !joined.Delivered || joined.Report == nil || joined.Report.ID != newReport.ID || len(before.Defects) != 0 ||
		slices.ContainsFunc(joined.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attests }) {
		t.Fatalf("fixture needs a delivered second launch with no attestation or earlier defect: attempt=%+v defects=%+v", joined, before.Defects)
	}

	facts := report.Facts{Summary: "Failed while working on the earlier checkout", Verdict: "fail", Commit: taskWorkflowHead}
	oldReport := decodeBody[report.Receipt](t, wantStatus(t, "record failure using the retired launch's original credential and binding",
		f.submit(t, attempt, oldBinding, oldWorker, facts), http.StatusOK))
	if oldReport.ID == "" || oldReport.ID == newReport.ID || oldReport.Status != report.Historical || oldReport.Launch != 1 || oldReport.Session != oldWorker.Token {
		t.Fatalf("late report did not retain the first launch identity: %+v", oldReport)
	}
	read := decodeBody[report.Receipt](t, wantStatus(t, "read the exact historical receipt", f.call(t,
		http.MethodGet, path+"/reports/"+oldReport.ID, oldWorker, nil), http.StatusOK))
	if read.ID != oldReport.ID || read.Status != report.Historical || !read.Facts.SameAs(facts) {
		t.Fatalf("historical read returned %+v, want receipt %s with the exact old failure", read, oldReport.ID)
	}
	retry := decodeBody[report.Receipt](t, wantStatus(t, "replay the exact old failure", f.submit(t, attempt, oldBinding, oldWorker, facts), http.StatusOK))
	if retry.ID != oldReport.ID || retry.Status != report.Historical {
		t.Fatalf("replay returned %+v, want the original historical receipt %s", retry, oldReport.ID)
	}
	changed := facts
	changed.Summary = "A different failure explanation for the earlier checkout"
	wantStatus(t, "refuse a changed failure explanation", f.submit(t, attempt, oldBinding, oldWorker, changed), http.StatusConflict)
	after := f.workflow(t)
	if current := taskAttemptIn(t, after, attempt); !current.Delivered || current.Report == nil || current.Report.ID != newReport.ID {
		t.Fatalf("the late report replaced or undelivered the second launch's report: %+v", current)
	}
	if len(after.Defects) != 0 || len(after.FailureRounds) != 0 {
		t.Fatalf("unattested historical receipt %s affected delivered attempt %s: defects=%+v rounds=%+v", oldReport.ID, attempt, after.Defects, after.FailureRounds)
	}
}

func TestRetiredAttestedReviewKeepsOnlyItsHistoricalReceipt(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	producer := f.take(t, "join", f.team)
	joiner := f.worker(t, "session-joiner")
	accepted := f.reportFor(t, producer, f.confirmAt(t, producer, joiner, taskWorkflowHead), joiner, report.Facts{
		Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-delivered-reviewer")
	binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	path := "/runs/" + review
	wantStatus(t, "retire the bound review before its report arrives", f.call(t, http.MethodDelete,
		path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
	recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
	before := f.workflow(t)
	if !taskAttemptIn(t, before, producer).Delivered || len(before.Defects) != 0 ||
		!slices.Equal(taskAttemptIn(t, before, review).Inputs, []workflowstore.AttemptInput{{Attempt: producer, Attests: true}}) {
		t.Fatalf("fixture needs the review's exact attested delivered input and no earlier defect: %+v", before)
	}
	facts := report.Facts{Summary: "Review found a defect in the delivered work", Verdict: "fail", Commit: taskWorkflowHead,
		Body: "{}", FailedTasks: []string{"join"}}
	late := decodeBody[report.Receipt](t, wantStatus(t, "record the original bound review's late failure",
		f.submit(t, review, binding, reviewer, facts), http.StatusOK))
	if late.ID == "" || !late.ForLaunch(f.issue.Key, review, 1, reviewer.Token) || late.Status != report.Historical || !late.Facts.SameAs(facts) {
		t.Fatalf("late review did not retain the signed historical receipt: %+v", late)
	}
	replay := decodeBody[report.Receipt](t, wantStatus(t, "replay the signed historical report",
		f.submit(t, review, binding, reviewer, facts), http.StatusOK))
	if replay.ID != late.ID || replay.Status != report.Historical || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay returned %+v, want the original historical receipt %s", replay, late.ID)
	}
	after := f.workflow(t)
	if len(after.Defects) != 0 {
		t.Fatalf("retired review receipt %s opened defects on delivered %s: %+v", late.ID, producer, after.Defects)
	}
	if kept := taskAttemptIn(t, after, producer); !kept.Delivered || kept.Report == nil || kept.Report.ID != accepted.ID ||
		taskAttemptIn(t, after, review).Report != nil || len(after.FailureRounds) != 0 {
		t.Fatalf("late review replaced standing work or opened a failure round: %+v", after)
	}
}
