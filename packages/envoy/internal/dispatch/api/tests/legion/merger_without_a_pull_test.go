//go:build testhooks

package legion_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAMergerWithoutAPullKeepsItsFirstPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		next map[string]any
		want int
	}{
		{"the same place", map[string]any{"repository": apitest.SettlementRepo, "revision": apitest.TaskWorkflowHead}, http.StatusOK},
		{"no place named", map[string]any{}, http.StatusOK},
		{"another repository", map[string]any{"repository": "o/elsewhere", "revision": apitest.TaskWorkflowHead}, http.StatusConflict},
		{"another commit", map[string]any{"repository": apitest.SettlementRepo, "revision": apitest.LifecycleNextHead}, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.HoldSettlementRepository(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			f.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			confirm := func(attempt string, worker testserver.TourCaller) string {
				t.Helper()
				binding := uuid.NewString()
				apitest.WantStatus(t, "confirm launch 1 with no pull request", f.Call(t, http.MethodPut,
					"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
						"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
						"repository": apitest.SettlementRepo, "revision": apitest.TaskWorkflowHead,
						"readiness_revision": f.LaunchRevision(t, attempt),
					}), http.StatusOK)
				return binding
			}
			work, implementer := f.Take(t, "work", f.Team), f.Worker(t, "session-pull-free-implementer")
			f.ReportFor(t, work, confirm(work, implementer), implementer,
				report.Facts{Summary: "Done with no pull request", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			review, reviewer := f.Take(t, "review", f.Team), f.Worker(t, "session-pull-free-reviewer")
			f.ReportReview(t, review, confirm(review, reviewer), reviewer, "pass")
			slots := generatedRoleSlots(f.Workflow(t), "work", "review")
			at := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" && slot.Ready })
			if at < 0 {
				t.Fatalf("the reviewed work has no ready merger: %+v", slots)
			}
			merger := testserver.TakeGeneratedRolesTask(t, f, slots[at])
			confirm(merger, f.Worker(t, "session-pull-free-merger"))
			first := *apitest.TaskAttemptIn(t, f.Workflow(t), merger).Launches[0].Placement
			apitest.WantStatus(t, "retire the merger's launch 1", f.Call(t, http.MethodDelete,
				"/runs/"+merger+"/launches/1", f.Daemon, nil), http.StatusOK)
			worker := f.Worker(t, "session-pull-free-merger-2")
			apitest.WantStatus(t, "launch 2 of the merger at "+tc.name, f.Call(t, http.MethodPut,
				"/runs/"+merger+"/launches/2"+apitest.DurableReportBind, f.Daemon, apitest.WithFields(map[string]any{
					"team_run": f.Team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
					"readiness_revision": f.LaunchRevision(t, merger),
				}, tc.next)), tc.want)
			if tc.want != http.StatusOK {
				return
			}
			launches := apitest.TaskAttemptIn(t, f.Workflow(t), merger).Launches
			if len(launches) != 2 || !reflect.DeepEqual(*launches[1].Placement, first) {
				t.Fatalf("the merger's launches are %+v, want launch 2 at launch 1's place %+v", launches, first)
			}
		})
	}
}
