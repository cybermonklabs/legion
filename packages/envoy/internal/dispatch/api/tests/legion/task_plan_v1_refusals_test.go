//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
)

// Once Dispatch records an issue's plan task, core.RequireTaskPlanSelection holds a write of a plan
// of tasks to the task's current holder. /api/v1 answers its refusals with the pairs it gives a
// plan-document write refused for the same reason, not with 500 INTERNAL: 409 STATE_STALE once the
// plan task is released and no team holds it, and 403 ROLE_HOLDER_FORBIDDEN to the issue's own
// daemon while another project's team holds it. Each case reads the same refusal from /api/v2
// first, for the same plan, so the fixture is the one that refuses.
func TestAV1TaskPlanWriteAnswersThePlanTaskCustodyRefusal(t *testing.T) {
	t.Parallel()
	selection := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{
		{"id": "work", "role": "implementer"}, {"id": "check", "role": "tester"},
	}}
	takenPlan := func(t *testing.T) (testserver.TaskWorkflowRig, string, string) {
		t.Helper()
		rig := testserver.NewTaskWorkflowRig(t)
		testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), "acme/source")
		rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
		holder, team := testserver.ActiveTaskTeam(t, rig.RouteTour)
		workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the issue's plan task",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
		if workflow.PlanCustody == nil {
			t.Fatalf("missing the issue's plan task: %+v", workflow)
		}
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "another project's team takes the issue's plan task",
			rig.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon, apitest.OutsideTaskTakeBody(
				holder.Issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
		return rig, team, grant.Attempt
	}
	refused := func(t *testing.T, rig testserver.TaskWorkflowRig, v2, v1 apicode.Code, message string) {
		t.Helper()
		plan := uuid.NewString()
		for _, want := range []struct {
			version string
			status  int
			code    string
		}{{"v2", v2.Status(), v2.Name()}, {"v1", v1.V1Status(), v1.V1Name()}} {
			route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
				Method: http.MethodPut, Pattern: "/api/" + want.version + "/issues/" + rig.Issue.Key + "/plans/" + plan,
			}})
			response := rig.Serve(rig.Request(t, *route, testserver.TourRequest{As: rig.Daemon, Body: selection}, ""))
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if response.Code != want.status || refusal.Code != want.code || refusal.Error != message {
				t.Errorf("the /api/%s plan write: status=%d body=%s, want %d %s %q",
					want.version, response.Code, response.Body.String(), want.status, want.code, message)
			}
		}
	}

	t.Run("a released plan task that no team holds", func(t *testing.T) {
		t.Parallel()
		rig, team, attempt := takenPlan(t)
		release := apitest.DecodeBody[struct {
			ID string `json:"release_id"`
		}](t, apitest.WantStatus(t, "a person closes the plan task's release",
			rig.Call(t, http.MethodPost, "/tasks/@plan/release/close", testserver.TourPerson("alice"), map[string]any{
				"team_run": team, "attempt": attempt,
			}), http.StatusOK))
		apitest.WantStatus(t, "the release opens with no planner launch to end",
			rig.Call(t, http.MethodPost, "/tasks/@plan/release/open", testserver.TourPerson("alice"), map[string]any{
				"team_run": team, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true,
			}), http.StatusOK)
		refused(t, rig, apicode.RunReportConflict, apicode.StateStale, "the run or launch is not current")
	})

	t.Run("a plan task another project's team holds", func(t *testing.T) {
		t.Parallel()
		rig, _, _ := takenPlan(t)
		refused(t, rig, apicode.RunReportForbidden, apicode.RoleHolderForbidden,
			"only the plan holder's current architect can write the plan")
	})
}
