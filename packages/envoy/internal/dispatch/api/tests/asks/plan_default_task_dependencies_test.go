//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func defaultTaskSlot(t *testing.T, rig testserver.TaskWorkflowRig, task string) workflowstore.TaskSlot {
	t.Helper()
	for _, slot := range testserver.ReadDependencyWorkflow(t, rig).Tasks {
		if slot.ID == task && !slot.Cancelled {
			return slot
		}
	}
	t.Fatalf("%s has no selected slot for %s", rig.Issue.Key, task)
	return workflowstore.TaskSlot{}
}

func TestPlanDependencySelectsOriginalDocumentlessTask(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.DefaultDependencyIssue(t, tour)
	waiter := testserver.DefaultDependencyIssue(t, tour)
	source.SetPlan(t, apitest.GraphTask("work"))
	ref := "dispatch://" + source.Issue.Key + "/tasks/default/work"
	local := "dispatch://" + waiter.Issue.Key + "/tasks/default/work"
	waiter.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("wait", ref), apitest.GraphTask("wait-local", local))
	selected := testserver.ReadDependencyWorkflow(t, waiter)
	if selected.Plan == nil || len(selected.Plan.Tasks) != 3 || len(selected.Plan.Tasks[1].QualifiedNeeds) != 1 {
		t.Fatalf("expected one canonical need for %s, got %+v", ref, selected.Plan)
	}
	if need := selected.Plan.Tasks[1].QualifiedNeeds[0]; need.Reference != ref || need.Issue != source.Issue.Key || need.TaskKey != "default/work" {
		t.Fatalf("canonical need = %+v, want %s and its original default/work key", need, ref)
	}
	reportWork := func(rig testserver.TaskWorkflowRig) string {
		t.Helper()
		team := uuid.NewString()
		attempt := rig.Take(t, "work", team)
		worker := rig.Worker(t, "session-default-"+strings.ToLower(rig.Issue.Key))
		binding := rig.Confirm(t, attempt, team, worker)
		apitest.WantStatus(t, "report work in "+rig.Issue.Key, rig.Submit(t, attempt, binding, worker,
			report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
		return attempt
	}
	reportWork(waiter)
	if slot := defaultTaskSlot(t, waiter, "wait-local"); !slot.Ready {
		t.Fatalf("the qualified local need did not use the original local result: %+v", slot)
	}
	if slot := defaultTaskSlot(t, waiter, "wait"); slot.Ready || len(slot.DependencyInputs) != 0 {
		t.Fatalf("a same-slug local result satisfied the foreign need: %+v", slot)
	}
	original := reportWork(source)
	slot := defaultTaskSlot(t, waiter, "wait")
	if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != source.Issue.Key ||
		slot.DependencyInputs[0].TaskKey != "default/work" || slot.DependencyInputs[0].Attempt != original {
		t.Fatalf("wait slot = %+v, want current original attempt %s from %s/default/work", slot, original, source.Issue.Key)
	}
}

func TestPlanDependencyRefusesUnavailableDocumentlessTasks(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.DefaultDependencyIssue(t, tour)
	waiter := testserver.DefaultDependencyIssue(t, tour)
	documented := testserver.NewDependencyPlanIssue(t, tour, "work")
	source.SetPlan(t, apitest.GraphTask("work"))
	waiter.SetPlan(t, apitest.GraphTask("work"))
	initial := testserver.ReadDependencyWorkflow(t, waiter).Plan
	if initial == nil || len(initial.Tasks) != 1 {
		t.Fatalf("expected the waiter's original selection, got %+v", initial)
	}
	refuse := func(ref string) {
		t.Helper()
		response := waiter.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), waiter.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{apitest.GraphTask("work"), apitest.GraphTask("wait", ref)},
		})
		apitest.AssertPlanDependencyRefusal(t, response, ref)
		if current := testserver.ReadDependencyWorkflow(t, waiter).Plan; current == nil || current.ID != initial.ID {
			t.Fatalf("refused need %s changed the selected plan: %+v", ref, current)
		}
	}
	refuse("dispatch://" + source.Issue.Key + "/tasks/default/missing")
	refuse("dispatch://" + source.Issue.Key + "/tasks/default/work/extra")
	refuse("dispatch://" + source.Issue.Key + "/tasks/default/%77ork")
	refuse("dispatch://" + documented.Issue.Key + "/tasks/default/work")
	ctx := t.Context()
	tx, err := tour.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	project := core.LegionProjectOfForTest(source.Issue.Key)
	if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, "alice", actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refuse("dispatch://" + source.Issue.Key + "/tasks/default/work")
}

func TestPlanDependencyKeepsRemovedDocumentlessWait(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.DefaultDependencyIssue(t, tour)
	waiter := testserver.DefaultDependencyIssue(t, tour)
	source.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("independent"))
	ref := "dispatch://" + source.Issue.Key + "/tasks/default/work"
	waiter.SetPlan(t, apitest.GraphTask("wait", ref))
	reverse := "dispatch://" + waiter.Issue.Key + "/tasks/default/wait"
	write := func(rig testserver.TaskWorkflowRig, tasks ...map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": tasks,
		})
	}
	apitest.AssertPlanDependencyRefusal(t, write(source, apitest.GraphTask("work", reverse), apitest.GraphTask("independent")), "cycle")
	apitest.WantStatus(t, "remove the original default task", write(source, apitest.GraphTask("independent")), http.StatusOK)
	if slot := defaultTaskSlot(t, waiter, "wait"); slot.Ready {
		t.Fatalf("removing the default task released the waiter: %+v", slot)
	}
	plan := testserver.ReadDependencyWorkflow(t, waiter).Plan
	if plan == nil || len(plan.Tasks) != 1 || len(plan.Tasks[0].QualifiedNeeds) != 1 || plan.Tasks[0].QualifiedNeeds[0].Reference != ref {
		t.Fatalf("the removal lost the original qualified need: %+v", plan)
	}
	newWaiter := testserver.DefaultDependencyIssue(t, tour)
	apitest.AssertPlanDependencyRefusal(t, write(newWaiter, apitest.GraphTask("wait", ref)), ref)
	var notices int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select count(*) from events e join delivery_intents d on d.event_id = e.id
		where e.issue_key = $1 and e.type = 'comment.created' and d.target = $2
		  and e.payload->>'body' like '%' || $3 || '%'
	`, waiter.Issue.Key, "role:"+api.LegionRoleTokenOfForTest(waiter.Issue.Key, "architect"), ref).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("durable notices for the removed default task = %d, err=%v, want 1", notices, err)
	}
}

func TestAPlanningTaskTakesAClosedBlockerAsAdmissionDoes(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	blocker := testserver.DefaultDependencyIssue(t, tour)
	waiter := testserver.DefaultDependencyIssue(t, tour)
	waiter.SetPlan(t, map[string]any{"id": "planner", "role": "planner", "needs": []string{}, "merges": false}, apitest.GraphTask("work"))
	apitest.WantStatus(t, "link the waiter to its blocker", waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"blocked_by": []string{blocker.Issue.Key}}), http.StatusOK)
	for _, task := range []string{"planner", "work"} {
		if slot := defaultTaskSlot(t, waiter, task); slot.Ready {
			t.Fatalf("%s/%s is ready while its blocker %s is open: %+v", waiter.Issue.Key, task, blocker.Issue.Key, slot)
		}
	}
	apitest.WantStatus(t, "close the blocker administratively", blocker.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"status": "done"}), http.StatusOK)
	if slot := defaultTaskSlot(t, waiter, "planner"); !slot.Ready || len(slot.DependencyInputs) != 0 {
		t.Fatalf("%s/planner = %+v once %s was closed done; want it ready with no input, as admission admits the waiter",
			waiter.Issue.Key, slot, blocker.Issue.Key)
	}
	if slot := defaultTaskSlot(t, waiter, "work"); slot.Ready || len(slot.DependencyInputs) != 0 {
		t.Fatalf("%s/work started to rely on an unverified close of %s: %+v", waiter.Issue.Key, blocker.Issue.Key, slot)
	}
}
