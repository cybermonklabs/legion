package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func designGateEditRequest(t *testing.T, artifactID, markdown string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"actor": adviceSessionActor("session-editor"),
		"ops":   []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}},
	})
	if err != nil {
		t.Fatalf("encode the edit: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

func TestTaskApprovalEditDoesNotWaitForGateList(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "planning", "role": "planner"})
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{})
	source := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "source-design.md", "# Design\n\nThe original scope.\n").Artifact.ID
	wantStatus(t, "publish the source gate without a project default", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": source, "holds": true}},
	}), http.StatusOK)
	approved := approveAdviceDocument(t, rig.handler, source)
	work, planner := rig.revision(t, "work"), rig.revision(t, "planning")
	editAdviceDocument(t, rig.handler, rig.issue.Document, "A change to the unrelated primary document.")
	if current := rig.revision(t, "work"); current != work {
		t.Fatalf("an unrelated document advanced readiness from %d to %d", work, current)
	}

	locked, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback(t.Context())
	if _, err := locked.Exec(t.Context(), "lock table design_gates in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, designGateEditRequest(t, source, "A change to the source scope while its gate list is locked."))
	wantStatus(t, "commit the source edit while the gate table is locked", response, http.StatusOK)
	if err := locked.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	if current := readApproval(t, rig.handler, source).Approval; current == nil || current.State != "stale" || current.LatestVersion != approved+1 {
		t.Fatalf("the source edit did not supersede approval of v%d: %+v", approved, current)
	}
	if current := rig.revision(t, "work"); current != work {
		t.Fatalf("a draft advanced the approval-dependent task from revision %d to %d", work, current)
	}
	if current := rig.revision(t, "planning"); current != planner {
		t.Fatalf("the source edit advanced the planner from revision %d to %d", planner, current)
	}
}
