package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskApprovalChangesInvalidateReadiness(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "planning", "role": "planner"})
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{model.GatedStepSpec})
	wantStatus(t, "publish the source's spec gate", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.issue.Document, "holds": true}},
	}), http.StatusOK)
	approveAdviceDocument(t, rig.handler, rig.issue.Document)
	planner := rig.revision(t, "planning")
	team := uuid.NewString()
	take := takeTaskBody(team, uuid.NewString(), rig.revision(t, "work"))
	restoreApproval := func() {
		t.Helper()
		reviewDocument(t, rig.handler, rig.issue.Document, "alice", "changes_requested", "Recheck the source scope.")
		approveAdviceDocument(t, rig.handler, rig.issue.Document)
		if got := rig.revision(t, "planning"); got != planner {
			t.Fatalf("the approval moved the unrelated planner's revision from %d to %d", planner, got)
		}
	}
	restoreApproval()
	wantStatus(t, "an old take stays stale after restoring approval", rig.call(t, http.MethodPost, "/tasks/work/take", rig.daemon, take), http.StatusConflict)
	grant := rig.take(t, "work", team)
	worker := rig.worker(t, "session-approval-fence")
	binding := uuid.NewString()
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": rig.launchRevision(t, grant)}
	restoreApproval()
	path := "/runs/" + grant + "/launches/1"
	wantStatus(t, "an old confirmation stays stale after restoring approval", rig.call(t, http.MethodPut, path, rig.daemon, confirm), http.StatusConflict)
	confirm["readiness_revision"] = rig.launchRevision(t, grant)
	wantStatus(t, "the current readiness confirms the original team's grant", rig.call(t, http.MethodPut, path, rig.daemon, confirm), http.StatusOK)
}
