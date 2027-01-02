//go:build testhooks

package workflow_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func createSettlementVerification(t *testing.T, f testserver.TaskSettlementFixture) string {
	t.Helper()
	return testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Exercise the bound work.")).ID
}

func seedSettlementRevisionPasses(t *testing.T, f testserver.TaskSettlementFixture, heads ...string) {
	t.Helper()
	artifact := createSettlementVerification(t, f)
	for i, head := range heads {
		seedStandaloneTesterCheck(t, f.TaskWorkflowRig, artifact, apitest.SettlementRepo, head, int64(i+1), "yes", "")
	}
	apitest.SeedExec(t, f.Database, "publish the serial of the standalone checks", `
		insert into check_state_serials (issue_key, serial, verification_serial) values ($1, $2, $2)
		on conflict (issue_key) do update set serial = excluded.serial, verification_serial = excluded.verification_serial,
		basis_owed = null`, f.Issue.Key, len(heads))
}

func settleRevisionChecks(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	if _, err := apidelivery.CheckStatesSettlerSettleRoundForTest(f.Settler, t.Context(), f.Issue.Key); err != nil {
		t.Fatal(err)
	}
}

func recordSettlementCheck(t *testing.T, f testserver.TaskSettlementFixture, check, head string) string {
	t.Helper()
	result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record "+check+" on its commit",
		apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue.Key+"/results",
			apitest.ResultBody(check, "pass", head, nil), "alice"), http.StatusCreated))
	if result.Result.ID == "" {
		t.Fatal("the recorded check result has no ID")
	}
	return result.Result.ID
}

func settlementPullFreeJoin(t *testing.T, attestJoin bool, additional ...map[string]any) (testserver.TaskSettlementFixture, report.Receipt) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{
		TaskWorkflowRig: rig,
		Team:            uuid.NewString(),
		Settler:         apidelivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(rig.Served), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{}),
	}
	join := map[string]any{"id": "join", "role": "joiner", "merges": false}
	test := map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}}
	if attestJoin {
		f.SetPlan(t, append([]map[string]any{join, test}, additional...)...)
	} else {
		parts := []string{"left", "right"}
		join["needs"], test["attests"], test["needs"] = parts, parts, []string{"join"}
		f.SetPlan(t, append([]map[string]any{
			{"id": "left", "role": "implementer", "merges": false},
			{"id": "right", "role": "implementer", "merges": false},
			join, test,
		}, additional...)...)
		for i, head := range []string{apitest.LifecycleNextHead, strings.Repeat("b", 40)} {
			attempt := f.Take(t, parts[i], f.Team)
			worker := f.Worker(t, "session-pull-free-"+parts[i])
			f.ReportFor(t, attempt, f.ConfirmRevision(t, attempt, worker, head), worker,
				report.Facts{Summary: "Completed " + parts[i], Commit: head, Body: "{}"})
		}
	}
	joined := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-pull-free-joiner")
	head := apitest.TaskWorkflowHead
	receipt := f.ReportFor(t, joined, f.ConfirmRevision(t, joined, joiner, head), joiner,
		report.Facts{Summary: "Joined the work", Commit: head, Body: "{}"})
	return f, receipt
}

func TestPullFreeTesterCannotSettleOnAnUnattestedPrerequisite(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "other", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}, "needs": []string{"other"}},
		map[string]any{"id": "control", "role": "tester", "attests": []string{"work"}, "needs": []string{"other"}})
	const checked, prerequisite = apitest.TaskWorkflowHead, apitest.LifecycleNextHead
	captured := make(map[string]string)
	for _, input := range []struct{ task, head string }{{"work", checked}, {"other", prerequisite}} {
		attempt := f.Take(t, input.task, f.Team)
		worker := f.Worker(t, "session-scope-"+input.task)
		f.ReportFor(t, attempt, f.ConfirmRevision(t, attempt, worker, input.head), worker,
			report.Facts{Summary: "Produced " + input.task, Commit: input.head, Body: "{}"})
		captured[input.task] = attempt
	}
	seedSettlementRevisionPasses(t, f, checked, prerequisite)
	for _, check := range []struct{ task, head, decision string }{
		{"control", checked, "pass"}, {"test", prerequisite, "waiting"},
	} {
		attempt := f.Take(t, check.task, f.Team)
		view := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
		if len(view.Inputs) != 2 || !slices.Contains(view.Inputs, report.AttemptInput{Attempt: captured["work"], Attests: true}) ||
			!slices.Contains(view.Inputs, report.AttemptInput{Attempt: captured["other"]}) {
			t.Fatalf("the tester did not capture one attested task and one prerequisite: %+v", view.Inputs)
		}
		worker := f.Worker(t, "session-scope-"+check.task)
		receipt := f.ReportFor(t, attempt, f.ConfirmRevision(t, attempt, worker, check.head), worker,
			report.Facts{Summary: "Measured the supplied revision", Commit: check.head, Verdict: "pass", Body: "{}"})
		got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
		if got.Report == nil || got.Report.ID != receipt.ID || string(got.Decision) != check.decision {
			t.Errorf("tester %s has decision %q, want %q for receipt %s", check.task, got.Decision, check.decision, receipt.ID)
		}
	}
}

func preparePullFreeTesterAcrossRepositories(t *testing.T, attests []string, localPull bool, remoteHead string) (testserver.TaskSettlementFixture, report.Receipt) {
	t.Helper()
	const otherRepository = "acme/other"
	f := testserver.NewTaskSettlementFixture(t)
	f.ServeRepositoryRead(otherRepository)
	tasks := []map[string]any{
		{"id": "local", "role": "implementer", "merges": false},
		{"id": "remote", "role": "implementer", "repository": otherRepository, "merges": false},
		{"id": "test", "role": "tester", "attests": attests},
	}
	if !localPull {
		createSettlementVerification(t, f)
		tasks = append(tasks, map[string]any{"id": "control", "role": "tester"})
	}
	f.SetPlan(t, tasks...)
	for _, input := range []struct{ task, repository, head string }{
		{"local", apitest.SettlementRepo, apitest.TaskWorkflowHead},
		{"remote", otherRepository, remoteHead},
	} {
		attempt := f.Take(t, input.task, f.Team)
		worker := f.Worker(t, "session-producer-"+input.task)
		binding := report.Binding{
			TeamRun: f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
			Repository: input.repository, Revision: input.head, ReadinessRevision: f.LaunchRevision(t, attempt),
		}
		if localPull && input.task == "local" {
			binding.PullRequest = apitest.SettlementPull
		}
		apitest.WantStatus(t, "confirm "+input.task+" in its own repository",
			f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, binding), http.StatusOK)
		facts := report.Facts{Summary: "Produced " + input.task, Commit: input.head, Body: "{}"}
		if localPull && input.task == "local" {
			facts.PullRequest = &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
		}
		f.ReportFor(t, attempt, binding.BindingID, worker, facts)
	}
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-scoped-tester")
	binding := f.ConfirmRevision(t, attempt, worker, apitest.TaskWorkflowHead)
	bound := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil ||
		launch.Placement.Repository != apitest.SettlementRepo || launch.Placement.Revision != apitest.TaskWorkflowHead ||
		launch.Placement.PullRequest != 0 || bound.JoinedInputAttempt != "" || len(bound.Inputs) != len(attests) {
		t.Fatalf("the tester did not bind to a single repository revision without a join: %+v", bound)
	}
	for _, input := range bound.Inputs {
		if !input.Attests {
			t.Fatalf("the fixture captured a prerequisite instead of an attested input: %+v", input)
		}
	}
	receipt := f.ReportFor(t, attempt, binding, worker,
		report.Facts{Summary: "Tested the local revision", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	if localPull {
		proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
		f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	} else {
		control := f.Take(t, "control", f.Team)
		f.ConfirmRevision(t, control, f.Worker(t, "session-local-revision-tester"), apitest.TaskWorkflowHead)
		recordSettlementCheck(t, f, "proof", apitest.TaskWorkflowHead)
		settleRevisionChecks(t, f)
		scope := readSettlementCheckScope(t, f, apitest.TaskWorkflowHead)
		if len(scope.RevisionChecks) != 1 || scope.RevisionChecks[0].Check != "proof" || scope.RevisionChecks[0].State != "yes" {
			t.Fatalf("the local revision does not hold the fixture's passing check: %+v", scope)
		}
	}
	return f, receipt
}

func TestPullFreeTesterSettlesWithinTheBoundRepository(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		localPull, priorPass, sameHead bool
	}{
		{name: "pull checks settle the pending receipt", localPull: true},
		{name: "pull checks keep the previously saved pass", localPull: true, priorPass: true},
		{name: "revision checks settle the pending receipt"},
		{name: "revision checks keep the previously saved pass", priorPass: true},
		{name: "pull checks settle the pending receipt when both repositories share a commit", localPull: true, sameHead: true},
		{name: "pull checks keep the previously saved pass when both repositories share a commit", localPull: true, priorPass: true, sameHead: true},
		{name: "revision checks settle the pending receipt when both repositories share a commit", sameHead: true},
		{name: "revision checks keep the previously saved pass when both repositories share a commit", priorPass: true, sameHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remoteHead := apitest.LifecycleNextHead
			if tc.sameHead {
				remoteHead = apitest.TaskWorkflowHead
			}
			f, receipt := preparePullFreeTesterAcrossRepositories(t, []string{"local", "remote"}, tc.localPull, remoteHead)
			if tc.priorPass {
				apitest.SeedExec(t, f.Database, "restore the original tester receipt already passed before deployment", `
					update workflow_run_reports set task_decision = 'pass',
						check_serial = (select serial from check_state_serials where issue_key = $1)
					where issue_key = $1 and id = $2`, f.Issue.Key, receipt.ID)
			}
			got := apitest.TaskAttemptIn(t, f.Workflow(t), receipt.Run)
			if got.Report == nil || got.Report.ID != receipt.ID || got.Decision != report.TaskPass || !got.PassStands {
				t.Fatalf("receipt %s has decision %q and pass standing %t, want its local repository's passing checks",
					receipt.ID, got.Decision, got.PassStands)
			}
			f.RequireStoredDecision(t, receipt.ID, "pass")
		})
	}
}

func TestPullFreeTesterNeedsAnAttestedProducerInTheBoundRepository(t *testing.T) {
	for _, head := range []string{apitest.LifecycleNextHead, apitest.TaskWorkflowHead} {
		t.Run(head, func(t *testing.T) {
			f, receipt := preparePullFreeTesterAcrossRepositories(t, []string{"remote"}, false, head)
			got := apitest.TaskAttemptIn(t, f.Workflow(t), receipt.Run)
			if got.Report == nil || got.Report.ID != receipt.ID || got.Decision != report.TaskWaiting || got.PassStands {
				t.Fatalf("receipt %s has decision %q and pass standing %t, want waiting for an attested producer here",
					receipt.ID, got.Decision, got.PassStands)
			}
		})
	}
}

func TestLegacyTesterWithoutARecordedJoinCannotPassBothProducers(t *testing.T) {
	f, _ := settlementPullFreeJoin(t, false)
	const head = apitest.LifecycleNextHead
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-legacy-without-join")
	binding := f.ConfirmRevision(t, attempt, worker, apitest.TaskWorkflowHead)
	apitest.SeedExec(t, f.Database, "restore the pre-deploy tester placement without a recorded join", `
		update workflow_run_launches set placement = jsonb_set(placement, '{revision}', to_jsonb($3::text))
		where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, attempt, head)
	apitest.SeedExec(t, f.Database, "remove metadata the earlier launcher did not save", `
		update workflow_task_attempts set task = task - 'joined_launches'
		where issue_key = $1 and id = $2`, f.Issue.Key, attempt)
	held := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if launch := held.LatestLaunch(); launch == nil || launch.Placement == nil || launch.Placement.Revision != head ||
		launch.Placement.PullRequest != 0 || len(held.Inputs) != 3 {
		t.Fatalf("the old launch did not hold the first revision and both captured producers: %+v", held)
	}
	seedSettlementRevisionPasses(t, f, head)
	receipt := f.ReportFor(t, attempt, binding, worker,
		report.Facts{Summary: "Checked only the first input", Commit: head, Body: "{}", Verdict: "pass"})
	got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if got.Report == nil || got.Report.ID != receipt.ID || got.Decision != report.TaskWaiting || got.PassStands {
		t.Fatalf("the original receipt must wait for a recorded join of both inputs: %+v", got)
	}
}

func newLegacyUnjoinedSettlement(t *testing.T) testserver.TaskSettlementFixture {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	project := core.LegionProjectOfForTest(f.Issue.Key)
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, f.Database.Pool, func(tx pgx.Tx) error {
		plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: uuid.NewString(), Issue: f.Issue.Key, Project: &project, Source: new("default"), Generation: new(int64(1)),
			Tasks: []workflowstore.PlanTask{
				{ID: "a", Role: "implementer", Merges: new(false)},
				{ID: "b", Role: "implementer", Merges: new(false)},
				{ID: "test", Role: "tester", Attests: []string{"a", "b"}},
			},
		}, model.Actor{Kind: "session", ID: "legion-daemon:" + project}, time.Now())
		if err != nil {
			return err
		}
		return workflowstore.SyncTaskPlan(ctx, tx, f.Issue.Key, nil, &plan, nil)
	}); err != nil {
		t.Fatalf("record the earlier selected plan: %v", err)
	}
	return f
}

func confirmLegacyUnjoinedTester(t *testing.T, f testserver.TaskSettlementFixture, attempt string, worker testserver.TourCaller,
	head string, first, second report.Receipt,
) string {
	t.Helper()
	setCommit := func(commit string) {
		t.Helper()
		apitest.SeedExec(t, f.Database, "set the component report's commit",
			`update workflow_run_reports set commit_id = $3 where issue_key = $1 and id = $2`, f.Issue.Key, second.ID, commit)
	}
	setCommit(first.Commit)
	binding := f.ConfirmRevision(t, attempt, worker, first.Commit)
	setCommit(second.Commit)
	apitest.SeedExec(t, f.Database, "restore the legacy tester's saved checkout", `
		update workflow_run_launches set placement = jsonb_set(placement, '{revision}', to_jsonb($3::text))
		where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, attempt, head)
	return binding
}
