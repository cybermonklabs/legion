//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTaskDraftKeepsStandingSourceApproval(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "take", "role": "implementer"}, map[string]any{"id": "confirm", "role": "implementer"})
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
	approved := apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
	publish := func(open bool) {
		t.Helper()
		route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v1/issues/" + rig.Issue.Key + "/design-gates"}})
		request := rig.Request(t, route, testserver.TourRequest{As: rig.Daemon, Body: map[string]any{
			"gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document, "holds": true}},
			"open":  open,
		}}, "")
		published := apitest.DecodeBody[issues.IssueDesignGatesForTest](t, apitest.WantStatus(t, "publish the daemon's gate display", rig.Serve(request), http.StatusOK))
		if published.Open == nil || *published.Open != open {
			t.Fatalf("expected gate display open=%t, got %+v", open, published)
		}
	}
	publish(true)
	team := uuid.NewString()
	takeRevision := rig.Revision(t, "take")
	take := apitest.TakeTaskBody(team, uuid.NewString(), takeRevision)
	grant := rig.Take(t, "confirm", team)
	confirmRevision := rig.LaunchRevision(t, grant)
	worker := rig.Worker(t, "session-standing-basis")
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": confirmRevision}

	testserver.SupersededByEdit(t, rig.Handler, rig.Issue.Document, "A draft note on another idea, outside the approved work.", approved)
	apitest.ReviewDocument(t, rig.Handler, rig.Issue.Document, "alice", "changes_requested", "Revise the unrequested draft note.")
	publish(false)
	if got := rig.Revision(t, "take"); got != takeRevision {
		t.Fatalf("the draft, its review, or its gate display changed the take revision from %d to %d", takeRevision, got)
	}
	if got := rig.LaunchRevision(t, grant); got != confirmRevision {
		t.Fatalf("the draft, its review, or its gate display changed the launch revision from %d to %d", confirmRevision, got)
	}
	apitest.WantStatus(t, "the saved take still cites the standing approval", rig.Call(t, http.MethodPost, "/tasks/take/take", rig.Daemon, take), http.StatusOK)
	apitest.WantStatus(t, "the saved launch still cites the standing approval", rig.Call(t, http.MethodPut, "/runs/"+grant+"/launches/1", rig.Daemon, confirm), http.StatusOK)
}

func TestTaskScopeRequestInvalidatesReadiness(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "take", "role": "implementer"}, map[string]any{"id": "confirm", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer"})
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{})
	apitest.WantStatus(t, "publish the original source gate", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document, "holds": true}},
	}), http.StatusOK)
	approved := apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
	team := uuid.NewString()
	takeRevision := rig.Revision(t, "take")
	reviewRevision := rig.Revision(t, "review")
	take := apitest.TakeTaskBody(team, uuid.NewString(), takeRevision)
	grant := rig.Take(t, "confirm", team)
	launchPath := "/runs/" + grant + "/launches/1"
	confirmRevision := rig.LaunchRevision(t, grant)
	worker := rig.Worker(t, "session-requested-basis")
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": confirmRevision}

	testserver.SupersededByEdit(t, rig.Handler, rig.Issue.Document, "The proposed replacement scope now includes a second deliverable.", approved)
	beforeRequestTake := rig.Revision(t, "take")
	beforeRequestConfirm := rig.LaunchRevision(t, grant)
	testserver.OpenApprovalAsk(t, rig.Handler, rig.Issue.Document)
	if got := rig.Revision(t, "take"); got <= beforeRequestTake {
		t.Fatalf("the explicit scope request did not advance the take revision: got %d after %d", got, beforeRequestTake)
	}
	if got := rig.LaunchRevision(t, grant); got <= beforeRequestConfirm {
		t.Fatalf("the explicit scope request did not advance the launch revision: got %d after %d", got, beforeRequestConfirm)
	}
	apitest.WantStatus(t, "a current snapshot still waits on the requested scope", rig.Call(t, http.MethodPost, "/tasks/take/take", rig.Daemon,
		apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "take"))), http.StatusConflict)
	apitest.WantStatus(t, "a current launch revision still waits on the requested scope", rig.Call(t, http.MethodPut, launchPath, rig.Daemon,
		apitest.WithFields(confirm, map[string]any{"readiness_revision": rig.LaunchRevision(t, grant)})), http.StatusConflict)
	apitest.WantStatus(t, "an independent checking task keeps its readiness while implementation waits", rig.Call(t, http.MethodPost,
		"/tasks/review/take", rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), reviewRevision)), http.StatusOK)

	apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
	apitest.WantStatus(t, "approval of the changed scope does not revive the saved take", rig.Call(t, http.MethodPost, "/tasks/take/take", rig.Daemon, take), http.StatusConflict)
	apitest.WantStatus(t, "approval of the changed scope does not revive the saved launch", rig.Call(t, http.MethodPut, launchPath, rig.Daemon, confirm), http.StatusConflict)
	rig.Take(t, "take", team)
	confirm["readiness_revision"] = rig.LaunchRevision(t, grant)
	apitest.WantStatus(t, "the current revision can confirm after the requested scope is approved", rig.Call(t, http.MethodPut, launchPath, rig.Daemon, confirm), http.StatusOK)
}

func TestARenewedScopeRequestInvalidatesReadinessForItsNewVersion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "take", "role": "implementer"})
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
	approved := apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
	testserver.SupersededByEdit(t, rig.Handler, rig.Issue.Document, "The proposed scope now includes a second deliverable.", approved)
	request := testserver.OpenApprovalAsk(t, rig.Handler, rig.Issue.Document)
	replied := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue.Key+"/comments",
		map[string]any{"ask_id": request, "body": "Please name the second deliverable."}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the request: status=%d body=%s", replied.Code, replied.Body.String())
	}
	testserver.EditAdviceDocument(t, rig.Handler, rig.Issue.Document, "The second deliverable is the report.")
	before := rig.Revision(t, "take")

	if renewed := testserver.OpenApprovalAsk(t, rig.Handler, rig.Issue.Document); renewed != request {
		t.Fatalf("the second request opened %s, want the open request %s renewed", renewed, request)
	}
	if got := rig.Revision(t, "take"); got <= before {
		t.Fatalf("the renewed request for a newer version did not advance the take revision: got %d after %d", got, before)
	}
}

func TestTaskApprovalIgnoresShadowedSourceDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
	source := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "work-scope.md", "# Scope\n\nOriginal cited work.\n").Artifact.ID
	apitest.WantStatus(t, "name the separate document governing this issue's work", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": source, "holds": true}},
	}), http.StatusOK)
	apitest.ApproveAdviceDocument(t, rig.Handler, source)
	saved := rig.Revision(t, "work")
	apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
	if got := rig.Revision(t, "work"); got != saved {
		t.Fatalf("approval of the shadowed primary document changed readiness from %d to %d", saved, got)
	}
	apitest.WantStatus(t, "the saved take still uses the original cited source", rig.Call(t, http.MethodPost, "/tasks/work/take",
		rig.Daemon, apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), saved)), http.StatusOK)
}
