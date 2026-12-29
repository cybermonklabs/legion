package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskCutoverKeepsAnOwnerPlanSelectedBeforeAStaleDefaultWrite(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	if before := rig.snapshot(t); len(before.Plan.Tasks) != 0 || len(before.Tasks) != 0 {
		t.Fatalf("planless issue already has selected work: %+v", before)
	}

	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#audit}\nCheck the report.\n:::\n")
	ownerID := uuid.NewString()
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select the architect's plan",
		rig.call(t, http.MethodPut, "/plans/"+ownerID, rig.daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{{"id": "audit", "role": "tester"}},
		}), http.StatusOK))
	if selected.ID != ownerID || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "audit" {
		t.Fatalf("selected plan = %+v, want the architect's audit", selected)
	}
	revision := rig.snapshot(t).Revision

	defaultID := uuid.NewString()
	got := decodeBody[model.PlanRecord](t, wantStatus(t, "apply the delayed request from the planless read",
		rig.call(t, http.MethodPut, "/plans/"+defaultID, rig.daemon, map[string]any{
			"source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "planning", "role": "planner"}},
		}), http.StatusOK))
	if got.ID != ownerID || got.Source != "owner" {
		t.Fatalf("delayed default returned plan %s (%s), want the selected owner plan %s", got.ID, got.Source, ownerID)
	}
	after := rig.snapshot(t)
	if after.Revision != revision || len(after.Tasks) != 1 || after.Tasks[0].ID != "audit" {
		t.Fatalf("delayed default changed the current work or revision: %+v", after)
	}
}

func TestStaleDefaultPlanReplayProjectsTheCurrentOwnerPlan(t *testing.T) {
	useQualifiedPlanWriter(t)
	rig := newTaskWorkflowRig(t)
	activateQualifiedNeedFixture(t, rig.database)
	foreign := defaultDependencyIssue(t, rig.routeTour)
	if legionProjectOf(foreign.issue.Key) == legionProjectOf(rig.issue.Key) {
		t.Fatal("fixture did not create a foreign dependency")
	}
	need := "dispatch://" + foreign.issue.Key
	project := legionProjectOf(foreign.issue.Key)
	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#audit}\nCheck the report.\n:::\n")
	ownerID := uuid.NewString()
	selected := wantStatus(t, "select the owner plan with the readable original dependency",
		rig.call(t, http.MethodPut, "/plans/"+ownerID, rig.daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{graphTask("audit", need)},
		}), http.StatusOK)
	if got := decodeBody[model.PlanRecord](t, selected); got.ID != ownerID || !strings.Contains(selected.Body.String(), need) {
		t.Fatalf("the selection did not record the original dependency: %s", selected.Body.String())
	}
	defaultID := uuid.NewString()
	replay := func(t *testing.T) string {
		t.Helper()
		response := wantStatus(t, "apply the delayed default after selection", rig.call(t, http.MethodPut, "/plans/"+defaultID, rig.daemon,
			map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "planning", "role": "planner"}}}), http.StatusOK)
		plan := decodeBody[model.PlanRecord](t, response)
		if plan.ID != ownerID || plan.Source != "owner" || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "audit" {
			t.Fatalf("delayed default did not return the retained owner plan: %+v", plan)
		}
		return response.Body.String()
	}
	if body := replay(t); !strings.Contains(body, need) {
		t.Fatalf("visible dependency was absent from the first replay: %s", body)
	}
	makeSightProjectPrivate(t, rig.routeTour, project)
	wantStatus(t, "the original daemon can no longer read the foreign issue",
		foreign.call(t, http.MethodGet, "", rig.daemon, nil), http.StatusNotFound)
	if body := replay(t); strings.Contains(body, foreign.issue.Key) {
		t.Fatalf("delayed default disclosed the now-private dependency: %s", body)
	}
}
