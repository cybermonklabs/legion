//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTaskApprovalEditDoesNotWaitForGateList(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "planning", "role": "planner"})
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{})
	source := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "source-design.md", "# Design\n\nThe original scope.\n").Artifact.ID
	apitest.WantStatus(t, "publish the source gate without a project default", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": source, "holds": true}},
	}), http.StatusOK)
	approved := apitest.ApproveAdviceDocument(t, rig.Handler, source)
	work, planner := rig.Revision(t, "work"), rig.Revision(t, "planning")
	testserver.EditAdviceDocument(t, rig.Handler, rig.Issue.Document, "A change to the unrelated primary document.")
	if current := rig.Revision(t, "work"); current != work {
		t.Fatalf("an unrelated document advanced readiness from %d to %d", work, current)
	}

	locked, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback(t.Context())
	if _, err := locked.Exec(t.Context(), "lock table design_gates in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, apitest.DesignGateEditRequest(t, source, "A change to the source scope while its gate list is locked."))
	apitest.WantStatus(t, "commit the source edit while the gate table is locked", response, http.StatusOK)
	if err := locked.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	if current := apitest.ReadApproval(t, rig.Handler, source).Approval; current == nil || current.State != "stale" || current.LatestVersion != approved+1 {
		t.Fatalf("the source edit did not supersede approval of v%d: %+v", approved, current)
	}
	if current := rig.Revision(t, "work"); current != work {
		t.Fatalf("a draft advanced the approval-dependent task from revision %d to %d", work, current)
	}
	if current := rig.Revision(t, "planning"); current != planner {
		t.Fatalf("the source edit advanced the planner from revision %d to %d", planner, current)
	}
}
