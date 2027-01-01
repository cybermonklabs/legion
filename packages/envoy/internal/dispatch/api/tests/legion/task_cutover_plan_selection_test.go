//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTaskCutoverKeepsAnOwnerPlanSelectedBeforeAStaleDefaultWrite(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	if before := rig.Snapshot(t); len(before.Plan.Tasks) != 0 || len(before.Tasks) != 0 {
		t.Fatalf("planless issue already has selected work: %+v", before)
	}

	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#audit}\nCheck the report.\n:::\n")
	ownerID := uuid.NewString()
	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the architect's plan",
		rig.Call(t, http.MethodPut, "/plans/"+ownerID, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{{"id": "audit", "role": "tester"}},
		}), http.StatusOK))
	if selected.ID != ownerID || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "audit" {
		t.Fatalf("selected plan = %+v, want the architect's audit", selected)
	}
	revision := rig.Snapshot(t).Revision

	defaultID := uuid.NewString()
	got := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "apply the delayed request from the planless read",
		rig.Call(t, http.MethodPut, "/plans/"+defaultID, rig.Daemon, map[string]any{
			"source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "planning", "role": "planner"}},
		}), http.StatusOK))
	if got.ID != ownerID || got.Source != "owner" {
		t.Fatalf("delayed default returned plan %s (%s), want the selected owner plan %s", got.ID, got.Source, ownerID)
	}
	after := rig.Snapshot(t)
	if after.Revision != revision || len(after.Tasks) != 1 || after.Tasks[0].ID != "audit" {
		t.Fatalf("delayed default changed the current work or revision: %+v", after)
	}
}

func TestStaleDefaultPlanReplayProjectsTheCurrentOwnerPlan(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.ActivateQualifiedNeedFixture(t, rig.Database)
	foreign := testserver.DefaultDependencyIssue(t, rig.RouteTour)
	if core.LegionProjectOfForTest(foreign.Issue.Key) == core.LegionProjectOfForTest(rig.Issue.Key) {
		t.Fatal("fixture did not create a foreign dependency")
	}
	need := "dispatch://" + foreign.Issue.Key
	project := core.LegionProjectOfForTest(foreign.Issue.Key)
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#audit}\nCheck the report.\n:::\n")
	ownerID := uuid.NewString()
	selected := apitest.WantStatus(t, "select the owner plan with the readable original dependency",
		rig.Call(t, http.MethodPut, "/plans/"+ownerID, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{apitest.GraphTask("audit", need)},
		}), http.StatusOK)
	if got := apitest.DecodeBody[model.PlanRecord](t, selected); got.ID != ownerID || !strings.Contains(selected.Body.String(), need) {
		t.Fatalf("the selection did not record the original dependency: %s", selected.Body.String())
	}
	defaultID := uuid.NewString()
	replay := func(t *testing.T) string {
		t.Helper()
		response := apitest.WantStatus(t, "apply the delayed default after selection", rig.Call(t, http.MethodPut, "/plans/"+defaultID, rig.Daemon,
			map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "planning", "role": "planner"}}}), http.StatusOK)
		plan := apitest.DecodeBody[model.PlanRecord](t, response)
		if plan.ID != ownerID || plan.Source != "owner" || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "audit" {
			t.Fatalf("delayed default did not return the retained owner plan: %+v", plan)
		}
		return response.Body.String()
	}
	if body := replay(t); !strings.Contains(body, need) {
		t.Fatalf("visible dependency was absent from the first replay: %s", body)
	}
	makeSightProjectPrivate(t, rig.RouteTour, project)
	apitest.WantStatus(t, "the original daemon can no longer read the foreign issue",
		foreign.Call(t, http.MethodGet, "", rig.Daemon, nil), http.StatusNotFound)
	if body := replay(t); strings.Contains(body, foreign.Issue.Key) {
		t.Fatalf("delayed default disclosed the now-private dependency: %s", body)
	}
}
