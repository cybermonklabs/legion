//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const plannedRetro = "look-back"

func TestTaskPlanWithoutRetroMergesAndClosesWithoutRetroSlots(t *testing.T) {
	r := newReopenRig(t)
	rig := r.TaskWorkflowRig
	rig.SetPlan(t, map[string]any{"id": "first", "role": "implementer", "merges": true})
	r.deliver(t, firstReopenMerge)
	r.requireClosed(t)
	requireRetroSlots(t, r, nil)
	var count int
	if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_slots
		where issue_key = $1 and task_key like 'generated/retro/%'`, r.Issue.Key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("the closed plan named no retro but PostgreSQL holds %d generated retro slots", count)
	}
	t.Log("verified close succeeded and PostgreSQL holds zero retro slots")
}

func TestPlannedRetroRunsBesideMergeAndReportsAfterClose(t *testing.T) {
	r := newReopenRig(t)
	m := firstReopenMerge
	review := preparePlannedRetro(t, r)
	wf := r.Workflow(t)
	work := apitest.TaskSlotIn(t, wf, m.task)
	merger := apitest.TaskSlotIn(t, wf, "generated/merger/1/"+work.Key)
	retro := apitest.TaskSlotIn(t, wf, plannedRetro)
	if !merger.Ready || !retro.Ready {
		t.Fatalf("after review, merger ready = %t, planned retro ready = %t, want both", merger.Ready, retro.Ready)
	}
	requireRetroSlots(t, r, []string{retro.Key})
	run := r.take(t, retro, m)
	run.binding = r.ConfirmAt(t, run.attempt, run.worker, m.head)
	stored := apitest.TaskAttemptIn(t, r.Workflow(t), run.attempt)
	if !slices.Equal(stored.Inputs, []workflowstore.AttemptInput{{Attempt: review}}) {
		t.Fatalf("planned retro inputs = %+v, want its declared review %s", stored.Inputs, review)
	}
	mergeAttempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, merger)
	mergeWorker := r.Worker(t, "session-planned-retro-merger")
	mergeBinding := r.ConfirmAt(t, mergeAttempt, mergeWorker, m.head)
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, api.ServerDepsForTest(r.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.SettlementRepo, Number: m.number, HeadSHA: m.head, HeadRef: "legion/" + r.Issue.Key + "-" + m.task,
		BaseRef: "main", IssueKey: &r.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
		State: "merged", MergeCommitSHA: m.landed, MergedAt: &now, EventAt: &now, CheckedAt: &now,
		VerifiedHeadRepository: apitest.SettlementRepo,
	})); err != nil {
		t.Fatal(err)
	}
	r.ReportFor(t, mergeAttempt, mergeBinding, mergeWorker, report.Facts{Summary: "Merged the work", Commit: m.head,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: m.number, MergeCommit: m.landed}})
	r.requireClosed(t)
	receipt := r.ReportFor(t, run.attempt, run.binding, run.worker, report.Facts{
		Summary: "Looked back at the work", Rating: new(4), RatingReason: new("The review caught a missing check."),
	})
	stored = apitest.TaskAttemptIn(t, r.Workflow(t), run.attempt)
	if stored.Report == nil || stored.Report.ID != receipt.ID || stored.Report.Rating == nil || *stored.Report.Rating != 4 || !stored.PassStands {
		t.Fatalf("the closed issue did not keep the retro's passing report and rating: %+v", stored)
	}
	requireRetroSlots(t, r, []string{retro.Key})
	t.Log("merger and planned retro were ready together, verified close succeeded, and Dispatch accepted the bound retro's rating after close")
}

func TestPlannedRetroRetriesInItsSlot(t *testing.T) {
	r := newReopenRig(t)
	preparePlannedRetro(t, r)
	retro := apitest.TaskSlotIn(t, r.Workflow(t), plannedRetro)
	run := r.take(t, retro, firstReopenMerge)
	run.binding = r.ConfirmAt(t, run.attempt, run.worker, firstReopenMerge.head)
	r.ReportFor(t, run.attempt, run.binding, run.worker, report.Facts{Summary: "Could not read the review", Verdict: "fail"})
	wf := r.Workflow(t)
	next := apitest.TaskSlotIn(t, wf, plannedRetro)
	if next.Key != retro.Key || next.Attempt == "" || next.Attempt == run.attempt || !next.LaunchReady {
		t.Fatalf("failed attempt %s in %s left retry slot %+v, want a new launchable attempt in the same slot", run.attempt, retro.Key, next)
	}
	if got := apitest.TaskAttemptIn(t, wf, next.Attempt).Previous; got != run.attempt {
		t.Fatalf("retry previous attempt = %s, want %s", got, run.attempt)
	}
	requireRetroSlots(t, r, []string{retro.Key})
	t.Log("one retro slot holds a new attempt linked to the failed one")
}

func TestReopenDoesNotAddRetroForDeliveredWork(t *testing.T) {
	r := newReopenRig(t)
	r.TaskWorkflowRig.SetPlan(t, map[string]any{"id": "first", "role": "implementer", "merges": true})
	r.deliver(t, firstReopenMerge)
	r.requireClosed(t)
	r.reopen(t, 2, "first", "second")
	requireRetroSlots(t, r, nil)
	if !apitest.TaskSlotIn(t, r.Workflow(t), "second").Ready {
		t.Fatal("the reopen did not offer the new planned work")
	}
	t.Log("the reopened plan offers its new work and no retro")
}

func TestGeneratedRetroUpgradeKeepsOnlyTheBoundRun(t *testing.T) {
	r := newReopenRig(t)
	r.TaskWorkflowRig.SetPlan(t,
		map[string]any{"id": "first", "role": "implementer", "merges": true},
		map[string]any{"id": "second", "role": "implementer", "merges": true})
	first := r.deliver(t, firstReopenMerge)
	r.deliver(t, secondReopenMerge)
	workflow := r.Workflow(t)
	started := generatedRetroKey(1, apitest.TaskSlotIn(t, workflow, "first").Key)
	unstarted := generatedRetroKey(1, apitest.TaskSlotIn(t, workflow, "second").Key)
	for _, key := range []string{started, unstarted} {
		apitest.SeedExec(t, r.Database, "pre-upgrade generated retro slot", `insert into workflow_task_slots
			(issue_key, task_key, task_id, merges) values ($1, $2, $2, false) on conflict do nothing`, r.Issue.Key, key)
	}
	attempt, binding := uuid.NewString(), uuid.NewString()
	worker := r.Worker(t, "session-retro-before-upgrade")
	apitest.SeedExec(t, r.Database, "pre-upgrade retro attempt", `insert into workflow_task_attempts
		(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select issue_key, $2::uuid, $3::text, $3::text, team_run, team_project, plan_id, plan_version,
			jsonb_build_object('id', $3::text, 'block_id', $3::text, 'role', 'retro'), now()
		from workflow_task_attempts where issue_key = $1 and id = $4::uuid`, r.Issue.Key, attempt, started, first)
	apitest.SeedExec(t, r.Database, "pre-upgrade retro inputs", `insert into workflow_task_attempt_inputs
		(issue_key, attempt, input_attempt, attests) values ($1, $2, $3, false)`, r.Issue.Key, attempt, first)
	apitest.SeedExec(t, r.Database, "pre-upgrade retro custody", `update workflow_task_slots
		set attempt = $3 where issue_key = $1 and task_key = $2`, r.Issue.Key, started, attempt)
	apitest.SeedExec(t, r.Database, "pre-upgrade retro binding", `insert into workflow_run_launches
		(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement, readiness_revision, durable_reports)
		select issue_key, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, $3, $4, $5, readiness_revision, true
		from workflow_task_slots where issue_key = $1 and task_key = $6`,
		r.Issue.Key, attempt, worker.Token, binding,
		report.Placement{Workspace: "issue", PlaceKey: r.Issue.Key, Repository: apitest.SettlementRepo}, started)

	requireRetroSlots(t, r, []string{started})
	r.requireTakeRefused(t, unstarted)
	r.requireClosed(t)
	receipt := r.ReportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Finished the pre-upgrade run", Rating: new(5), RatingReason: new("The task boundaries fit."),
	})
	wf := r.Workflow(t)
	saved := apitest.TaskAttemptIn(t, wf, attempt)
	if slot := apitest.TaskSlotIn(t, wf, started); slot.Attempt != attempt || slot.Ready || slot.LaunchReady ||
		saved.Report == nil || saved.Report.ID != receipt.ID || saved.Report.Rating == nil || *saved.Report.Rating != 5 {
		t.Fatalf("the original generated slot did not keep its accepted report: slot %+v, attempt %+v", slot, saved)
	}
	t.Log("Dispatch refused the unstarted legacy slot and kept the pre-upgrade attempt's accepted rating")
}

func TestProductionCheckStillHoldsCloseWithoutRetro(t *testing.T) {
	r := newReopenRig(t)
	r.selectPlan(t, 1, "first")
	r.deliver(t, firstReopenMerge)
	key := workflowstore.GeneratedProductionTaskKey(1, apitest.TaskSlotIn(t, r.Workflow(t), "first").Key)
	testserver.WantCloseRefused(t, r.close.Close(t, r.Daemon, uuid.NewString(), r.close.Revision(t)), apicode.CloseCheckPending, key)
	production := apitest.TaskSlotIn(t, r.Workflow(t), key)
	r.report(t, r.launch(t, r.take(t, production, firstReopenMerge)))
	r.requireClosed(t)
	requireRetroSlots(t, r, nil)
	t.Log("close returned CLOSE_CHECK_PENDING until the production check passed, then closed")
}

func preparePlannedRetro(t *testing.T, r reopenRig) string {
	t.Helper()
	m := firstReopenMerge
	doc := testserver.CreateIssueDocument(t, r.Handler, r.Issue.Key, "plan.md",
		":::plan_task{#first}\nImplement the change.\n:::\n\n:::plan_task{#review}\nReview the change.\n:::\n\n:::plan_task{#look-back}\nReview how the plan worked for the first pull request.\n:::\n")
	apitest.WantStatus(t, "select the architect's plan", r.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), r.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
		"tasks": []map[string]any{
			{"id": m.task, "role": "implementer", "merges": true},
			{"id": "review", "role": "reviewer", "attests": []string{m.task}},
			{"id": plannedRetro, "role": "retro", "needs": []string{"review"}},
		},
	}), http.StatusOK)
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, m.number, m.head, "open", r.Issue.Key)
	apitest.VerifyFixturePullRepository(t, r.Database, apitest.SettlementRepo, m.number)
	apitest.SeedExec(t, r.Database, "complete pull request attribution", `update pull_request_heads
		set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
		apitest.SettlementRepo, m.number, r.Issue.Key)
	work := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), m.task))
	worker := r.Worker(t, "session-planned-retro-implementer")
	r.ReportFor(t, work, r.ConfirmAt(t, work, worker, m.head), worker, report.Facts{
		Summary: "Work published", Body: "{}", Commit: m.head,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: m.number},
	})
	if retro := apitest.TaskSlotIn(t, r.Workflow(t), plannedRetro); retro.Ready {
		t.Fatalf("the retro started before its declared review: %+v", retro)
	}
	review := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "review"))
	reviewer := r.Worker(t, "session-planned-retro-reviewer")
	r.ReportReview(t, review, r.ConfirmAt(t, review, reviewer, m.head), reviewer, "pass")
	return review
}

func requireRetroSlots(t *testing.T, r reopenRig, want []string) {
	t.Helper()
	var got []string
	for _, slot := range r.Workflow(t).Tasks {
		if slot.Role == "retro" {
			got = append(got, slot.Key)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("workflow retro slots = %q, want %q", got, want)
	}
}
