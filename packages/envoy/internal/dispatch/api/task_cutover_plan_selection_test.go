package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskCutoverKeepsAnOwnerPlanSelectedBeforeAStaleDefaultWrite(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	if before := rig.snapshot(t); len(before.Plan.Tasks) != 0 || len(before.Tasks) != 0 {
		t.Fatalf("planless issue already has selected work: %+v", before)
	}

	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#audit role=\"tester\"}\nCheck the report.\n:::\n")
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
