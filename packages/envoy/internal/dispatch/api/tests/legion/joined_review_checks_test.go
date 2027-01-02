//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const joinedReviewPullNumber = 70

func TestJoinedReviewConfirmsWithoutWindowOrRecordedChecks(t *testing.T) {
	r, join, binding, attempt, worker := joinedReviewCheckFixture(t)
	if evidence, err := core.ReadReviewCIEvidence(t.Context(), r.Database.Pool, binding.Repository, join.Commit); err != nil ||
		evidence.Known || len(evidence.Runs) != 0 || len(evidence.Statuses) != 0 {
		t.Fatalf("the joined head must begin without CI evidence: %+v (%v)", evidence, err)
	}
	view := r.Workflow(t)
	if pull := view.Pull(binding.Repository, joinedReviewPullNumber); pull == nil || pull.GitHubReadiness != nil {
		t.Fatalf("the joined pull must be in a repository without merge-window configuration: %+v", pull)
	}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	response := apitest.WantStatus(t, "confirm without CI evidence in this repository", r.Call(t, http.MethodPut, path, r.Daemon, binding), http.StatusOK)
	confirmation := apitest.DecodeBody[report.Confirmation](t, response)
	if p := confirmation.Placement; p == nil || p.PullRequest != joinedReviewPullNumber || p.Revision != join.Commit {
		t.Fatalf("confirmation selected %+v, want the joined pull at %s", p, join.Commit)
	}
	if held := readJoinedAttestationAttempt(t, r, attempt, r.Daemon); len(held.Launches) != 1 || held.JoinedInputAttempt != join.Run {
		t.Fatalf("the confirmed review did not record one bound launch of the selected join: %+v", held)
	}
	receipt := r.ReportFor(t, attempt, binding.BindingID, worker, report.Facts{
		Summary: "Reviewed the selected joined revision", Verdict: "pass", Commit: join.Commit, Body: "{}",
	})
	held := readJoinedAttestationAttempt(t, r, attempt, r.Daemon)
	if held.Report == nil || held.Report.ID != receipt.ID || held.Decision != report.TaskPass || !held.PassStands {
		t.Fatalf("report with no policy or checks decided %q (pass stands: %t), want the joined review to pass", held.Decision, held.PassStands)
	}
}

func TestJoinedReviewConfirmationWaitsForChecks(t *testing.T) {
	r, join, binding, attempt, _ := joinedReviewCheckFixture(t)
	ci := cieventstest.New(t, r.Database.Pool)
	check := cieventstest.Run{Repo: mergewindowtest.Repo, SHA: join.Commit, Name: "ci-ok", ID: 9201, SuiteID: 9200, Status: "in_progress"}
	ci.Runs(check)
	evidence, err := core.ReadReviewCIEvidence(t.Context(), r.Database.Pool, binding.Repository, join.Commit)
	if err != nil || !evidence.Known || len(evidence.Runs) != 1 ||
		evidence.Runs[0].Name != "ci-ok" || evidence.Runs[0].Status != "in_progress" {
		t.Fatalf("the joined head must begin with ci-ok in progress: %+v (%v)", evidence, err)
	}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	response := r.Call(t, http.MethodPut, path, r.Daemon, binding)
	if held := readJoinedAttestationAttempt(t, r, attempt, r.Daemon); len(held.Launches) != 0 {
		t.Fatalf("confirm returned HTTP %d and committed %d launch(es) while ci-ok was in progress", response.Code, len(held.Launches))
	}
	apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_REVIEW_CHECKS_PENDING",
		fmt.Sprintf("%s#%d", binding.Repository, joinedReviewPullNumber), check.Name)
	t.Logf("pending ci-ok: confirm HTTP %d, zero committed launches", response.Code)

	check.Status, check.Conclusion = "completed", "success"
	ci.Runs(check)
	response = apitest.WantStatus(t, "confirm after the selected pull's check ends", r.Call(t, http.MethodPut, path, r.Daemon, binding), http.StatusOK)
	confirmation := apitest.DecodeBody[report.Confirmation](t, response)
	if p := confirmation.Placement; p == nil || p.PullRequest != joinedReviewPullNumber || p.Revision != join.Commit {
		t.Fatalf("confirmation selected %+v, want the joined pull at %s", p, join.Commit)
	}
	held := readJoinedAttestationAttempt(t, r, attempt, r.Daemon)
	if launch := held.LatestLaunch(); len(held.Launches) != 1 || launch.Session != binding.Session || held.JoinedInputAttempt != join.Run {
		t.Fatalf("the confirmed review did not record one bound launch of the selected join: %+v", held)
	}
	t.Logf("completed ci-ok: confirm HTTP %d, one bound launch", response.Code)
}

func TestJoinedReviewFirstReportWaitsForCheckObservation(t *testing.T) {
	r, join, binding, attempt, worker := joinedReviewCheckFixture(t)
	apitest.SeedExec(t, r.Database, "clear the fixture's initial readiness observation", `
		update pull_request_window_facts set github_readiness = null where repo = $1 and number = $2`,
		binding.Repository, joinedReviewPullNumber)
	apitest.SeedExec(t, r.Database, "watch the joined pull's repository", `
		insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, binding.Repository)
	unread := r.Workflow(t)
	if pull := unread.Pull(binding.Repository, joinedReviewPullNumber); pull == nil || pull.GitHubReadiness == nil {
		t.Fatalf("the joined pull must have a configured window before its first readiness observation: %+v", pull)
	} else if readiness := pull.GitHubReadiness; readiness.Head != "" || readiness.State != report.GitHubReadinessUnknown {
		t.Fatalf("readiness before its first observation = %+v, want unknown without a head", readiness)
	}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, path, r.Daemon, binding), http.StatusConflict, "RUN_REPORT_REVIEW_CHECKS_PENDING",
		fmt.Sprintf("%s#%d", binding.Repository, joinedReviewPullNumber), "not been observed")
	if held := readJoinedAttestationAttempt(t, r, attempt, r.Daemon); len(held.Launches) != 0 {
		t.Fatalf("the configured window without an observation committed %d launch(es), want zero", len(held.Launches))
	}

	apitest.SeedExec(t, r.Database, "record check policy without a check rollup", `
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main',
			'read_at', clock_timestamp(), 'repository_id', $4::bigint, 'pull_id', $5::bigint,
			'rules', jsonb_build_object('ref', 'main', 'required', '[]'::jsonb, 'checks', jsonb_build_object('read', true))))
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
		binding.Repository, joinedReviewPullNumber, join.Commit, mergewindowtest.RepositoryID, mergewindowtest.PullRequestID(joinedReviewPullNumber))
	recordAlreadyConfirmedJoinedReview(t, r, join, binding, attempt)
	if evidence, err := core.ReadReviewCIEvidence(t.Context(), r.Database.Pool, binding.Repository, join.Commit); err != nil || evidence.Known {
		t.Fatalf("the joined head must begin without CI evidence: %+v (%v)", evidence, err)
	}
	view := r.Workflow(t)
	if pull := view.Pull(binding.Repository, joinedReviewPullNumber); pull == nil || pull.GitHubReadiness == nil ||
		pull.GitHubReadiness.Head != join.Commit || pull.GitHubReadiness.State != report.GitHubReadinessUnknown {
		t.Fatalf("the joined pull must have a configured policy without a check rollup: %+v", pull)
	}

	receipt := r.ReportFor(t, attempt, binding.BindingID, worker, report.Facts{
		Summary: "Reviewed the selected joined revision", Verdict: "pass", Commit: join.Commit, Body: "{}",
	})
	held := readJoinedAttestationAttempt(t, r, attempt, r.Daemon)
	if held.Report == nil || held.Report.ID != receipt.ID || held.Decision != report.TaskWaiting || held.PassStands {
		t.Fatalf("the first report without observations decided %q (pass stands: %t), want waiting for the selected pull", held.Decision, held.PassStands)
	}
	if reads := held.ReviewChecks; len(reads) != 1 || reads[0].Number != joinedReviewPullNumber ||
		reads[0].Head != join.Commit || reads[0].Reason != "checks_unread" {
		t.Fatalf("waiting report read checks %+v, want unread checks at the joined head", reads)
	}
	t.Logf("first report recorded: decision %q, checks %q", held.Decision, held.ReviewChecks[0].Reason)

	ci := cieventstest.New(t, r.Database.Pool)
	ci.Suite(cieventstest.Suite{Repo: binding.Repository, SHA: join.Commit, ID: 9300, Count: 0})
	settler := apiDelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	for round := range 5 {
		more, err := apiDelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key)
		if err != nil {
			t.Fatalf("settle joined review checks: %v", err)
		}
		if !more {
			break
		}
		if round == 4 {
			t.Fatal("the review still owed a check-state read after five rounds")
		}
	}
	held = readJoinedAttestationAttempt(t, r, attempt, r.Daemon)
	if held.Report == nil || held.Report.ID != receipt.ID || held.Decision != report.TaskPass || !held.PassStands {
		t.Fatalf("an observed completed zero-job suite did not settle the original receipt: decision %q, checks %+v", held.Decision, held.ReviewChecks)
	}
	t.Logf("observed zero-job suite: original report decided %q", held.Decision)
}

func joinedReviewCheckFixture(t *testing.T) (joinedInputRig, report.Receipt, report.Binding, string, testserver.TourCaller) {
	t.Helper()
	r := newJoinedInputRig(t)
	left, right, joined := attestationCommits(t, r)
	r.Open(t, joinedReviewPullNumber, "joined", joined)
	r.SetPlan(t, attestationPlan(map[string]any{
		"id": "review", "role": "reviewer", "attests": []string{"left", "right"}, "needs": []string{"join"},
	})...)
	r.Run(t, "left", "session-joined-ci-left", left, 0, "{}")
	r.Run(t, "right", "session-joined-ci-right", right, 0, "{}")
	join := r.Run(t, "join", "session-joined-ci-join", joined, joinedReviewPullNumber, "{}")
	attempt := r.Take(t, "review", r.Team)
	worker := r.Worker(t, "session-joined-ci-review")
	binding := report.Binding{Session: worker.Token, AgentKey: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
		Repository: mergewindowtest.Repo, Revision: joined, ReadinessRevision: r.LaunchRevision(t, attempt)}
	return r, join, binding, attempt, worker
}

func recordAlreadyConfirmedJoinedReview(t *testing.T, r joinedInputRig, join report.Receipt, binding report.Binding, attempt string) {
	t.Helper()
	ctx := t.Context()
	tx, err := r.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, r.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	review := workflow.Attempt(attempt)
	turn, err := workflow.LaunchTurn(ctx, tx, review, 1)
	if err != nil {
		t.Fatal(err)
	}
	pull := workflow.JoinedReportPull(workflow.Attempt(join.Run), binding.Repository)
	if pull == nil {
		t.Fatal("the joining report has no selected pull")
	}
	place := &report.Placement{Workspace: "issue", PlaceKey: r.Issue.Key, Repository: binding.Repository, Revision: join.Commit,
		PullRequest: pull.Number, RepositoryID: pull.RepositoryID, PullID: pull.PullID}
	launch := workflowstore.RunLaunch{Run: attempt, Number: 1, BindingID: binding.BindingID, Session: binding.Session, AgentKey: binding.AgentKey,
		Placement: place, ReadinessRevision: binding.ReadinessRevision, DurableReports: true}
	if _, err := workflow.ConfirmTaskLaunch(ctx, tx, review, launch, turn, nil, false); err != nil {
		t.Fatalf("record the launch already confirmed before the check gate: %v", err)
	}
	if err := workflow.RecordJoinedLaunchBasis(ctx, tx, review, 1, workflowstore.JoinedLaunchBasis{Attempt: join.Run, Pull: pull}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
