//go:build testhooks

package workflow_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAssignedPullLaunchRetriesWhileSignedIntakeHoldsTheHeadLock(t *testing.T) {
	t.Parallel()
	t.Run("recorded_identity", func(t *testing.T) {
		t.Parallel()
		checkAssignedPullLaunchLock(t, false)
	})
	t.Run("prepared_name", func(t *testing.T) {
		t.Parallel()
		checkAssignedPullLaunchLock(t, true)
	})
}

func checkAssignedPullLaunchLock(t *testing.T, prepared bool) {
	t.Helper()
	const repo, number, head = apitest.SettlementRepo, 73, apitest.TaskWorkflowHead
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	body := "Dispatch: " + rig.Issue.Key
	want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: repo, PullRequest: number,
		Revision: head, RepositoryID: repositoryID, PullID: pullID}
	task := map[string]any{"id": "checker", "role": "tester", "repository": repo, "pull_request": number}
	team := uuid.NewString()
	var attempt string
	if prepared {
		attempt = uuid.NewString()
		importID, planID := uuid.NewString(), uuid.NewString()
		input := map[string]any{
			"import_id": importID,
			"plan":      map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{task}},
			"attempts":  []map[string]any{{"id": attempt, "task": "checker", "team_run": team, "current": true, "prepared_placement": want}},
		}
		apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input), importID, planID, 1)
	} else {
		testserver.ServeOriginalPullWithBody(t, rig, http.StatusOK, repo, body)
		rig.SetPlan(t, task)
		attempt = rig.Take(t, "checker", team)
		if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
			where repo = $1 and number = $2 and pull_repository_id = $3 and pull_request_id = $4
			  and head_sha = $5 and signed_launch_observation is null`, repo, number, repositoryID, pullID, head); got != 1 {
			t.Fatalf("exact unsigned provider head matches %d rows, want one", got)
		}
	}
	worker := rig.Worker(t, "session-assigned-pull-lock-checker")
	binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Session: worker.Token,
		Repository: repo, PullRequest: number, Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt)}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	const pending = "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"

	assertRows := func(stage string, wantLaunches, wantReceipts int64) {
		t.Helper()
		launches := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches
			where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt)
		receipts := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
			where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt)
		if launches != wantLaunches || receipts != wantReceipts {
			t.Fatalf("%s left %d launch bindings and %d receipts, want %d bindings and %d receipts", stage, launches, receipts, wantLaunches, wantReceipts)
		}
		t.Logf("%s left %d launch bindings and %d receipts", stage, launches, receipts)
	}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusServiceUnavailable, pending)

	ctx := t.Context()
	intake, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = intake.Rollback(ctx) }()
	if err := store.LockAdvisory(ctx, intake, store.PullRequestHeadLockOf(repo, number)); err != nil {
		t.Fatal(err)
	}
	busy := rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
	assertRows("confirmation while intake held the pull lock", 0, 0)
	apitest.RequireRefused(t, busy, http.StatusServiceUnavailable, pending)
	if err := intake.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusServiceUnavailable, pending)

	observe := signedPullConsumer(t, rig, false, signedPullBase)
	observe(repo, number, repositoryID, pullID, time.Now().UTC().Truncate(time.Second).Add(-time.Minute), "opened", body)
	checkSignedPullHead(t, rig, repo, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	stale := binding
	stale.ReadinessRevision++
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon, stale), http.StatusConflict, "RUN_REPORT_CONFLICT")
	assertRows("confirmation with a stale readiness revision", 0, 0)

	for _, stage := range []string{"retry after signed intake", "replay the same launch"} {
		answer := apitest.WantStatus(t, stage, rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusOK)
		if got := apitest.DecodeBody[report.Confirmation](t, answer).Placement; got == nil || *got != want {
			t.Fatalf("%s returned placement %+v, want %+v", stage, got, want)
		}
		assertRows(stage, 1, 0)
	}

	pull := report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID}
	submission := report.Submission{Launch: 1, BindingID: binding.BindingID, Facts: report.Facts{
		Summary: "Checked the assigned pull request", Body: "{}", Commit: head, PullRequest: &pull,
	}}
	key := uuid.NewString()
	first := apitest.WantStatus(t, "submit the bound worker's report", rig.Serve(rig.ReportRequest(t, attempt, worker, submission, key)), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, first)
	if receipt.ID == "" || !receipt.ForLaunch(rig.Issue.Key, attempt, 1, worker.Token) ||
		receipt.Commit != head || receipt.PullRequest == nil || *receipt.PullRequest != pull {
		t.Fatalf("receipt %+v does not name this worker's launch and exact pull %+v at %s", receipt, pull, head)
	}
	replay := apitest.WantStatus(t, "replay the same report", rig.Serve(rig.ReportRequest(t, attempt, worker, submission, key)), http.StatusOK)
	if !apitest.Replayed(replay) || replay.Body.String() != first.Body.String() {
		t.Fatal("report replay did not return the original receipt")
	}
	assertRows("report submission and replay", 1, 1)
}
