package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskDraftKeepsStandingSourceApproval(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "take", "role": "implementer"}, map[string]any{"id": "confirm", "role": "implementer"})
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{model.GatedStepSpec})
	approved := approveAdviceDocument(t, rig.handler, rig.issue.Document)
	publish := func(open bool) {
		t.Helper()
		route := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/v1/issues/" + rig.issue.Key + "/design-gates"}}
		request := rig.request(t, route, tourRequest{As: rig.daemon, Body: map[string]any{
			"gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.issue.Document, "holds": true}},
			"open":  open,
		}}, "")
		published := decodeBody[issueDesignGates](t, wantStatus(t, "publish the daemon's gate display", rig.serve(request), http.StatusOK))
		if published.Open == nil || *published.Open != open {
			t.Fatalf("expected gate display open=%t, got %+v", open, published)
		}
	}
	publish(true)
	team := uuid.NewString()
	takeRevision := rig.revision(t, "take")
	take := takeTaskBody(team, uuid.NewString(), takeRevision)
	grant := rig.take(t, "confirm", team)
	confirmRevision := rig.launchRevision(t, grant)
	worker := rig.worker(t, "session-standing-basis")
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": confirmRevision}

	supersededByEdit(t, rig.handler, rig.issue.Document, "A draft note on another idea, outside the approved work.", approved)
	reviewDocument(t, rig.handler, rig.issue.Document, "alice", "changes_requested", "Revise the unrequested draft note.")
	publish(false)
	if got := rig.revision(t, "take"); got != takeRevision {
		t.Fatalf("the draft, its review, or its gate display changed the take revision from %d to %d", takeRevision, got)
	}
	if got := rig.launchRevision(t, grant); got != confirmRevision {
		t.Fatalf("the draft, its review, or its gate display changed the launch revision from %d to %d", confirmRevision, got)
	}
	wantStatus(t, "the saved take still cites the standing approval", rig.call(t, http.MethodPost, "/tasks/take/take", rig.daemon, take), http.StatusOK)
	wantStatus(t, "the saved launch still cites the standing approval", rig.call(t, http.MethodPut, "/runs/"+grant+"/launches/1", rig.daemon, confirm), http.StatusOK)
}

func TestTaskScopeRequestInvalidatesReadiness(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "take", "role": "implementer"}, map[string]any{"id": "confirm", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer"})
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{})
	wantStatus(t, "publish the original source gate", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.issue.Document, "holds": true}},
	}), http.StatusOK)
	approved := approveAdviceDocument(t, rig.handler, rig.issue.Document)
	team := uuid.NewString()
	takeRevision := rig.revision(t, "take")
	reviewRevision := rig.revision(t, "review")
	take := takeTaskBody(team, uuid.NewString(), takeRevision)
	grant := rig.take(t, "confirm", team)
	launchPath := "/runs/" + grant + "/launches/1"
	confirmRevision := rig.launchRevision(t, grant)
	worker := rig.worker(t, "session-requested-basis")
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": confirmRevision}

	supersededByEdit(t, rig.handler, rig.issue.Document, "The proposed replacement scope now includes a second deliverable.", approved)
	beforeRequestTake := rig.revision(t, "take")
	beforeRequestConfirm := rig.launchRevision(t, grant)
	openApprovalAsk(t, rig.handler, rig.issue.Document)
	if got := rig.revision(t, "take"); got <= beforeRequestTake {
		t.Fatalf("the explicit scope request did not advance the take revision: got %d after %d", got, beforeRequestTake)
	}
	if got := rig.launchRevision(t, grant); got <= beforeRequestConfirm {
		t.Fatalf("the explicit scope request did not advance the launch revision: got %d after %d", got, beforeRequestConfirm)
	}
	wantStatus(t, "a current snapshot still waits on the requested scope", rig.call(t, http.MethodPost, "/tasks/take/take", rig.daemon,
		takeTaskBody(team, uuid.NewString(), rig.revision(t, "take"))), http.StatusConflict)
	wantStatus(t, "a current launch revision still waits on the requested scope", rig.call(t, http.MethodPut, launchPath, rig.daemon,
		withFields(confirm, map[string]any{"readiness_revision": rig.launchRevision(t, grant)})), http.StatusConflict)
	wantStatus(t, "an independent checking task keeps its readiness while implementation waits", rig.call(t, http.MethodPost,
		"/tasks/review/take", rig.daemon, takeTaskBody(team, uuid.NewString(), reviewRevision)), http.StatusOK)

	approveAdviceDocument(t, rig.handler, rig.issue.Document)
	wantStatus(t, "approval of the changed scope does not revive the saved take", rig.call(t, http.MethodPost, "/tasks/take/take", rig.daemon, take), http.StatusConflict)
	wantStatus(t, "approval of the changed scope does not revive the saved launch", rig.call(t, http.MethodPut, launchPath, rig.daemon, confirm), http.StatusConflict)
	rig.take(t, "take", team)
	confirm["readiness_revision"] = rig.launchRevision(t, grant)
	wantStatus(t, "the current revision can confirm after the requested scope is approved", rig.call(t, http.MethodPut, launchPath, rig.daemon, confirm), http.StatusOK)
}

func TestARenewedScopeRequestInvalidatesReadinessForItsNewVersion(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "take", "role": "implementer"})
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{model.GatedStepSpec})
	approved := approveAdviceDocument(t, rig.handler, rig.issue.Document)
	supersededByEdit(t, rig.handler, rig.issue.Document, "The proposed scope now includes a second deliverable.", approved)
	request := openApprovalAsk(t, rig.handler, rig.issue.Document)
	replied := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue.Key+"/comments",
		map[string]any{"ask_id": request, "body": "Please name the second deliverable."}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the request: status=%d body=%s", replied.Code, replied.Body.String())
	}
	editAdviceDocument(t, rig.handler, rig.issue.Document, "The second deliverable is the report.")
	before := rig.revision(t, "take")

	if renewed := openApprovalAsk(t, rig.handler, rig.issue.Document); renewed != request {
		t.Fatalf("the second request opened %s, want the open request %s renewed", renewed, request)
	}
	if got := rig.revision(t, "take"); got <= before {
		t.Fatalf("the renewed request for a newer version did not advance the take revision: got %d after %d", got, before)
	}
}

func TestTaskApprovalIgnoresShadowedSourceDocument(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{model.GatedStepSpec})
	source := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "work-scope.md", "# Scope\n\nOriginal cited work.\n").Artifact.ID
	wantStatus(t, "name the separate document governing this issue's work", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": source, "holds": true}},
	}), http.StatusOK)
	approveAdviceDocument(t, rig.handler, source)
	saved := rig.revision(t, "work")
	approveAdviceDocument(t, rig.handler, rig.issue.Document)
	if got := rig.revision(t, "work"); got != saved {
		t.Fatalf("approval of the shadowed primary document changed readiness from %d to %d", saved, got)
	}
	wantStatus(t, "the saved take still uses the original cited source", rig.call(t, http.MethodPost, "/tasks/work/take",
		rig.daemon, takeTaskBody(uuid.NewString(), uuid.NewString(), saved)), http.StatusOK)
}
