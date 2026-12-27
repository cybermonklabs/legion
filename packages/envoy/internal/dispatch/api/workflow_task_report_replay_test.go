package api

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestTaskReportRetirementPreservesSubmissionIdentityAndDisposition(t *testing.T) {
	for _, disposition := range []string{report.Applied, report.Historical} {
		t.Run(disposition, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask())
			attempt := f.take(t, "join", f.team)
			worker := f.worker(t, "session-joiner")
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
			path := "/runs/" + attempt
			repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
			facts := report.Facts{Summary: "Joined work", Commit: taskWorkflowHead, Verdict: "pass",
				PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull, RepositoryID: repositoryID, PullID: pullID}}
			if disposition == report.Historical {
				wantStatus(t, "retire the launch before its report arrives",
					f.call(t, http.MethodDelete, path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
				wantStatus(t, "a late correction needs an actual returned predecessor",
					f.call(t, http.MethodPut, path+"/report", worker, map[string]any{
						"launch": 1, "binding_id": binding, "after_receipt": uuid.NewString(),
						"summary": facts.Summary, "commit": facts.Commit, "verdict": facts.Verdict, "pull_request": facts.PullRequest,
					}), http.StatusConflict)
			}
			original := decodeBody[report.Receipt](t, wantStatus(t, "submit the original report",
				f.submit(t, attempt, binding, worker, facts), http.StatusOK))
			if original.ID == "" || !reflect.DeepEqual(facts, original.Facts) {
				t.Fatalf("original receipt did not retain its exact report facts: %+v", original)
			}
			if disposition == report.Applied {
				wantStatus(t, "apply the accepted receipt", f.call(t, http.MethodPut,
					path+"/report-applications/"+original.ID, f.daemon, nil), http.StatusOK)
				wantStatus(t, "retire the launch with its applied report",
					f.call(t, http.MethodDelete, path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
			}
			repeated := decodeBody[report.Receipt](t, wantStatus(t, "retry the same submission after retirement",
				f.submit(t, attempt, binding, worker, facts), http.StatusOK))
			if repeated.ID != original.ID || repeated.Status != disposition || !reflect.DeepEqual(facts, repeated.Facts) {
				t.Fatalf("retry returned %+v, want receipt %s in state %s with its exact facts", repeated, original.ID, disposition)
			}
			changed := facts
			changed.PullRequest = &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull + 1}
			wantStatus(t, "the same submission cannot change its result pull request",
				f.submit(t, attempt, binding, worker, changed), http.StatusConflict)
			wantStatus(t, "a correction cannot name a receipt that was never returned",
				f.call(t, http.MethodPut, path+"/report", worker, map[string]any{
					"launch": 1, "binding_id": binding, "after_receipt": original.ID,
					"summary": facts.Summary, "commit": facts.Commit, "verdict": facts.Verdict, "pull_request": facts.PullRequest,
				}), http.StatusConflict)
			var stored int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`,
				f.issue.Key, attempt).Scan(&stored); err != nil || stored != 1 {
				t.Fatalf("there are %d receipts after retries, want the original only: %v", stored, err)
			}
		})
	}
}
