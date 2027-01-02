//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestSignedPullReportSelectsDeliveryInBothOrders(t *testing.T) {
	t.Parallel()
	const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	for _, order := range []string{"report_first", "event_first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			observe := startSignedPullIntake(t, rig)
			rig.ServeTaskPullIdentity(repo, number)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			worker := rig.Worker(t, "session-signed-pull-report")
			binding := rig.Confirm(t, attempt, team, worker)
			pull := report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID}
			submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
				Summary: "Finished the work", Body: "{}", Commit: head, PullRequest: &pull,
			}}
			key := uuid.NewString()
			countReceipts := func() int64 {
				t.Helper()
				return apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
					where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt)
			}
			client := api.ServerDepsForTest(rig.Served).ResultsGitHubForAPI()
			path := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
			send := func(handler http.Handler, stage string) *httptest.ResponseRecorder {
				t.Helper()
				before := rig.Github.Requests()
				if _, status, _, err := client.Read(t.Context(), "ghs_tour", path); err != nil || status != http.StatusOK || rig.Github.Requests()-before != 1 {
					t.Fatalf("%s counter control: HTTP %d, requests %d: %v", stage, status, rig.Github.Requests()-before, err)
				}
				before = rig.Github.Requests()
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, rig.ReportRequest(t, attempt, worker, submission, key))
				if got := rig.Github.Requests() - before; got != 0 {
					t.Errorf("%s made %d GitHub requests, want zero", stage, got)
				}
				t.Logf("%s: counter control saw one GitHub request, worker route returned HTTP %d with %d requests and %d receipts",
					stage, answer.Code, rig.Github.Requests()-before, countReceipts())
				return answer
			}
			if order == "report_first" {
				apitest.RequireRefused(t, send(rig.Handler, "report before the signed event"), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				if got := countReceipts(); got != 0 {
					t.Fatalf("report without a signed observation wrote %d receipts, want zero", got)
				}
			}
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + rig.Issue.Key
			observe(repo, number, repositoryID, pullID, at, "opened", body)
			checkSignedPullHead(t, rig, repo, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
			restarted := http.NewServeMux()
			testserver.RegisterJoined(t, restarted, *api.ServerDepsForTest(rig.Served))
			accepted := apitest.WantStatus(t, "accept the report on the stored observation", send(restarted, "report after the signed event"), http.StatusOK)
			receipt := apitest.DecodeBody[report.Receipt](t, accepted)
			if receipt.ID == "" || receipt.Status != report.Accepted || !receipt.ForLaunch(rig.Issue.Key, attempt, 1, worker.Token) ||
				receipt.Commit != head || receipt.PullRequest == nil || *receipt.PullRequest != pull {
				t.Fatalf("accepted receipt = %+v, want the report for the exact launch and pull %+v at %s", receipt, pull, head)
			}
			replayed := apitest.WantStatus(t, "replay the same report", send(restarted, "report replay"), http.StatusOK)
			if !apitest.Replayed(replayed) || replayed.Body.String() != accepted.Body.String() || countReceipts() != 1 {
				t.Fatal("the replay did not return the one stored receipt verbatim")
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
				where id = $1 and pull_identity_checked and pull_repository_id = $2 and pull_request_id = $3`, receipt.ID, repositoryID, pullID); got != 1 {
				t.Fatalf("checked receipt with the signed repository and pull IDs matches %d rows, want one", got)
			}
			readWorkflow := func() *workflowstore.TaskWorkflow {
				t.Helper()
				workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				return workflow
			}
			workflow := readWorkflow()
			selected := workflow.DeliveryPull(workflow.Attempt(attempt))
			if selected == nil || selected.Repository != repo || selected.Number != number || selected.Head != head ||
				selected.RepositoryID != repositoryID || selected.PullID != pullID || !workflow.OwnsMergeDuty(workflow.Attempt(attempt), selected) {
				t.Fatalf("merge selection = %+v, want attempt %s to own %+v at %s", selected, attempt, pull, head)
			}
			apitest.SeedExec(t, rig.Database, "record the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now()) on conflict do nothing`, repo, signedPullBase)
			observe(repo, number, repositoryID, pullID, at.Add(time.Second), "closed", body)
			workflow = readWorkflow()
			delivered := workflow.DeliveryPull(workflow.Attempt(attempt))
			if delivered == nil || delivered.Repository != repo || delivered.Number != number || delivered.Head != head ||
				delivered.RepositoryID != repositoryID || delivered.PullID != pullID || workflow.DeliveryMerge(delivered) != head {
				t.Fatalf("protected delivery = %+v, want the selected pull %+v at %s on main", delivered, pull, head)
			}
		})
	}
}
