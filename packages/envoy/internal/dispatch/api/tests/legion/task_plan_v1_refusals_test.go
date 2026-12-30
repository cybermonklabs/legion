//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// Once Dispatch records an issue's plan task, core.RequireTaskPlanSelection holds a write of a plan
// of tasks to the task's current holder. /api/v1 answers that refusal as /api/v2 does, not as 500
// INTERNAL: 409 RUN_REPORT_CONFLICT while the plan task has no current holder, and 403
// RUN_REPORT_FORBIDDEN to the issue's own daemon once another project's team holds the task. Each
// case first reads the refusal from /api/v2 on the same issue, so the fixture is the one that
// refuses.
func TestAV1TaskPlanWriteAnswersThePlanTaskCustodyRefusal(t *testing.T) {
	t.Parallel()
	selection := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{
		{"id": "work", "role": "implementer"}, {"id": "check", "role": "tester"},
	}}
	put := func(t *testing.T, rig testserver.TaskWorkflowRig, version string) *httptest.ResponseRecorder {
		t.Helper()
		route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
			Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.Issue.Key + "/plans/" + uuid.NewString(),
		}})
		return rig.Serve(rig.Request(t, *route, testserver.TourRequest{As: rig.Daemon, Body: selection}, ""))
	}
	refusedInBoth := func(t *testing.T, rig testserver.TaskWorkflowRig, status int, code string) {
		t.Helper()
		apitest.RequireRefused(t, put(t, rig, "v2"), status, code)
		apitest.RequireRefused(t, put(t, rig, "v1"), status, code)
	}

	t.Run("a recorded plan task with no current holder", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
		if _, err := rig.Database.Pool.Exec(t.Context(), `insert into workflow_task_slots (issue_key, task_key, task_id)
			values ($1, $2, $2) on conflict do nothing`, rig.Issue.Key, workflowstore.PlanningTaskKey); err != nil {
			t.Fatalf("record the plan task of %s: %v", rig.Issue.Key, err)
		}
		refusedInBoth(t, rig, http.StatusConflict, "RUN_REPORT_CONFLICT")
	})

	t.Run("a plan task another project's team holds", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), "acme/source")
		rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
		holder, team := testserver.ActiveTaskTeam(t, rig.RouteTour)
		workflow := apitest.DecodeBody[api.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the issue's plan task",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
		if workflow.PlanCustody == nil {
			t.Fatalf("missing the issue's plan task: %+v", workflow)
		}
		apitest.WantStatus(t, "the other project's team takes the issue's plan task",
			rig.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon, apitest.OutsideTaskTakeBody(
				holder.Issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK)
		refusedInBoth(t, rig, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	})
}
