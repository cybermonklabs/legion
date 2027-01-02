//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestReviewerReportRefusesDifferentPullAtSameHead(t *testing.T) {
	t.Parallel()
	const repo, assignedNumber, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	const otherNumber = assignedNumber + 1
	repositoryID, assignedID := apitest.TestPullIDs(repo, assignedNumber)
	_, otherID := apitest.TestPullIDs(repo, otherNumber)

	rig := testserver.NewTaskWorkflowRig(t)
	observe := startSignedPullIntake(t, rig)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	observe(repo, assignedNumber, repositoryID, assignedID, at, "opened", body)
	observe(repo, otherNumber, repositoryID, otherID, at.Add(time.Second), "opened", body)
	checkSignedPullHead(t, rig, repo, assignedNumber, repositoryID, assignedID, "open", rig.Issue.Key, true, false)
	checkSignedPullHead(t, rig, repo, otherNumber, repositoryID, otherID, "open", rig.Issue.Key, true, false)

	rig.SetPlan(t, map[string]any{"id": "review", "role": "reviewer", "repository": repo, "pull_request": assignedNumber})
	team := uuid.NewString()
	attempt := rig.Take(t, "review", team)
	worker := rig.Worker(t, "session-assigned-reviewer")
	binding := rig.Confirm(t, attempt, team, worker)
	var placement report.Placement
	err := rig.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1 and binding_id = $3::uuid`,
		rig.Issue.Key, attempt, binding).Scan(&placement)
	if err != nil || placement.Repository != repo || placement.PullRequest != assignedNumber || placement.Revision != head ||
		placement.RepositoryID != repositoryID || placement.PullID != assignedID {
		t.Fatalf("stored reviewer placement = %+v, want %s#%d at %s with IDs (%d, %d): %v",
			placement, repo, assignedNumber, head, repositoryID, assignedID, err)
	}

	countReceipts := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
			where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt)
	}
	if got := countReceipts(); got != 0 {
		t.Fatalf("new reviewer launch already has %d receipts, want zero", got)
	}
	facts := report.Facts{Summary: "Reviewed the assigned change", Body: `{"review":"Reviewed the change."}`, Commit: head, Verdict: "pass"}
	submit := func(pull *report.ResultPullRequest) *httptest.ResponseRecorder {
		t.Helper()
		submission := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
		submission.PullRequest = pull
		return rig.Serve(rig.ReportRequest(t, attempt, worker, submission, uuid.NewString()))
	}
	other := &report.ResultPullRequest{Repository: repo, Number: otherNumber, RepositoryID: repositoryID, PullID: otherID}
	refused := submit(other)
	if got := countReceipts(); refused.Code != http.StatusBadRequest || got != 0 {
		t.Fatalf("report for %s#%d on launch bound to #%d returned HTTP %d with %d receipts, want HTTP 400 RUN_REPORT_INPUT and zero receipts: %s",
			repo, otherNumber, assignedNumber, refused.Code, got, refused.Body.String())
	}
	apitest.RequireRefused(t, refused, http.StatusBadRequest, "RUN_REPORT_INPUT")

	assigned := &report.ResultPullRequest{Repository: repo, Number: assignedNumber, RepositoryID: repositoryID, PullID: assignedID}
	apitest.SeedExec(t, rig.Database, "observe a different immutable ID at the assigned number", `update pull_request_heads
		set pull_request_id = $3 where repo = $1 and number = $2`, repo, assignedNumber, otherID+1)
	conflict := submit(assigned)
	if got := countReceipts(); conflict.Code != http.StatusConflict || got != 0 {
		t.Fatalf("report for #%d with a conflicting observed pull ID returned HTTP %d with %d receipts, want HTTP 409 RUN_REPORT_CONFLICT and zero receipts: %s",
			assignedNumber, conflict.Code, got, conflict.Body.String())
	}
	apitest.RequireRefused(t, conflict, http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.SeedExec(t, rig.Database, "restore the assigned pull's observation", `update pull_request_heads
		set pull_request_id = $3 where repo = $1 and number = $2`, repo, assignedNumber, assignedID)

	response := apitest.WantStatus(t, "accept the review without an explicit result pull", submit(nil), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, response)
	if receipt.ID == "" || receipt.Status != report.Accepted || !receipt.ForLaunch(rig.Issue.Key, attempt, 1, worker.Token) ||
		!receipt.Facts.SameAs(facts) {
		t.Fatalf("receipt = %+v, want an accepted review on the bound launch with facts %+v", receipt, facts)
	}
	if got := countReceipts(); got != 1 {
		t.Fatalf("review without an explicit result pull left %d receipts, want one", got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
		where id = $1 and pull_identity_checked and pull_repository_id = $2 and pull_request_id = $3`,
		receipt.ID, repositoryID, assignedID); got != 1 {
		t.Fatalf("receipt %s matches %d rows with the assigned repository and pull IDs, want one", receipt.ID, got)
	}
}
