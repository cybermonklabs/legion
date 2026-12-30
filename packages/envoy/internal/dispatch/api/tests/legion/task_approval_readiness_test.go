//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskApprovalChangesInvalidateReadiness(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "planning", "role": "planner"})
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
	apitest.WantStatus(t, "publish the source's spec gate", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document, "holds": true}},
	}), http.StatusOK)
	apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
	planner := rig.Revision(t, "planning")
	team := uuid.NewString()
	take := apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))
	restoreApproval := func() {
		t.Helper()
		apitest.ReviewDocument(t, rig.Handler, rig.Issue.Document, "alice", "changes_requested", "Recheck the source scope.")
		apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
		if got := rig.Revision(t, "planning"); got != planner {
			t.Fatalf("the approval moved the unrelated planner's revision from %d to %d", planner, got)
		}
	}
	restoreApproval()
	apitest.WantStatus(t, "an old take stays stale after restoring approval", rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon, take), http.StatusConflict)
	grant := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-approval-fence")
	binding := uuid.NewString()
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, grant)}
	restoreApproval()
	path := "/runs/" + grant + "/launches/1"
	apitest.WantStatus(t, "an old confirmation stays stale after restoring approval", rig.Call(t, http.MethodPut, path, rig.Daemon, confirm), http.StatusConflict)
	confirm["readiness_revision"] = rig.LaunchRevision(t, grant)
	apitest.WantStatus(t, "the current readiness confirms the original team's grant", rig.Call(t, http.MethodPut, path, rig.Daemon, confirm), http.StatusOK)
}
