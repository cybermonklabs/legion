//go:build testhooks

package legion_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestAGeneratedRoleWithoutAPullKeepsItsFirstPlace(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"merger", "retro"} {
		testAGeneratedRoleWithoutAPullKeepsItsFirstPlace(t, role)
	}
}

func testAGeneratedRoleWithoutAPullKeepsItsFirstPlace(t *testing.T, role string) {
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
		t.Run(role+"/"+tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.HoldSettlementRepository(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			f.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			work, implementer := f.Take(t, "work", f.Team), f.Worker(t, "session-pull-free-implementer")
			f.ReportFor(t, work, f.ConfirmRevision(t, work, implementer, apitest.TaskWorkflowHead), implementer,
				report.Facts{Summary: "Done with no pull request", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			review, reviewer := f.Take(t, "review", f.Team), f.Worker(t, "session-pull-free-reviewer")
			f.ReportReview(t, review, f.ConfirmRevision(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
			slots := generatedRoleSlots(f.Workflow(t), "work", "review")
			at := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == role && slot.Ready })
			if at < 0 {
				t.Fatalf("the reviewed work has no ready %s: %+v", role, slots)
			}
			attempt := testserver.TakeGeneratedRolesTask(t, f, slots[at])
			f.ConfirmRevision(t, attempt, f.Worker(t, "session-pull-free-"+role), apitest.TaskWorkflowHead)
			first := *apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Launches[0].Placement
			apitest.WantStatus(t, "retire the "+role+"'s launch 1", f.Call(t, http.MethodDelete,
				"/runs/"+attempt+"/launches/1", f.Daemon, nil), http.StatusOK)
			worker := f.Worker(t, "session-pull-free-"+role+"-2")
			apitest.WantStatus(t, "launch 2 of the "+role+" at "+tc.name, f.Call(t, http.MethodPut,
				"/runs/"+attempt+"/launches/2"+apitest.DurableReportBind, f.Daemon, apitest.WithFields(map[string]any{
					"team_run": f.Team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
					"readiness_revision": f.LaunchRevision(t, attempt),
				}, tc.next)), tc.want)
			if tc.want != http.StatusOK {
				return
			}
			launches := apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Launches
			if len(launches) != 2 || !reflect.DeepEqual(*launches[1].Placement, first) {
				t.Fatalf("the %s's launches are %+v, want launch 2 at launch 1's place %+v", role, launches, first)
			}
		})
	}
}
