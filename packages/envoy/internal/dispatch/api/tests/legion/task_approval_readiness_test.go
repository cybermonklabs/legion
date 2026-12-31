//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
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

// A design-gate write that changes the documents the issue's task approval rests on moves the readiness of the
// tasks that produce work (TaskDesignReadinessChanged), so a take or launch confirm sent at the old readiness is
// refused as stale. The daemon reads an issue again only on an event of that issue (its intake hands each event
// to the issue worker), so the write appends a task change of the issue for each task it moved. A write that
// moves no readiness appends none (design_gate_changes_test.go). Both writers of the gates are covered: the
// daemon's PUT /api/v1/issues/{key}/design-gates and a PATCH /issues/{key} of the gates alone.
func TestADesignGateWriteThatMovesTaskReadinessAppendsATaskChange(t *testing.T) {
	t.Parallel()
	gate := func(document string) []map[string]any {
		return []map[string]any{{"step": model.GatedStepSpec, "artifact_id": document, "holds": true}}
	}
	for _, route := range []struct {
		name  string
		write func(t *testing.T, rig testserver.TaskWorkflowRig, document string) *httptest.ResponseRecorder
	}{
		{"the daemon's v1 PUT", func(t *testing.T, rig testserver.TaskWorkflowRig, document string) *httptest.ResponseRecorder {
			route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
				Method: http.MethodPut, Pattern: "/api/v1/issues/" + rig.Issue.Key + "/design-gates"}})
			return rig.Serve(rig.Request(t, route, testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"gates": gate(document)}}, ""))
		}},
		{"a PATCH of the gates alone", func(t *testing.T, rig testserver.TaskWorkflowRig, document string) *httptest.ResponseRecorder {
			return rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"design_gates": gate(document)})
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
			source := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "work-scope.md", "# Scope\n\nThe cited work.\n").Artifact.ID
			taskChanges := func() int64 {
				t.Helper()
				return apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = $2 and seq > 0 and payload->>'task' = 'work'`,
					rig.Issue.Key, report.TaskChangedEvent)
			}
			before, work, changes := rig.Snapshot(t).Revision, rig.Revision(t, "work"), taskChanges()
			apitest.WantStatus(t, "name a separate document governing the issue's work", route.write(t, rig, source), http.StatusOK)
			moved := rig.Revision(t, "work")
			if moved == work {
				t.Fatalf("premise: the gate write left the work task's readiness revision at %d, but naming a document other than the "+
					"configured primary one changes the task approval scope (taskApprovalGateScopeChanged)", work)
			}
			if got := taskChanges(); got != changes+1 {
				t.Fatalf("the gate write moved the work task's readiness revision from %d to %d and appended %d task changes of it to %s "+
					"(workflow revision %d, then %d), want one: a take or launch confirm sent at the old readiness is refused as stale, "+
					"and without an event of the issue the daemon does not read it again", work, moved, got-changes, rig.Issue.Key,
					before, rig.Snapshot(t).Revision)
			}
			before, changes = rig.Snapshot(t).Revision, taskChanges()
			apitest.WantStatus(t, "name the same document again", route.write(t, rig, source), http.StatusOK)
			if got, revision, appended := rig.Revision(t, "work"), rig.Snapshot(t).Revision, taskChanges()-changes; got != moved || revision != before || appended != 0 {
				t.Fatalf("the same gate written again left the work task's readiness revision at %d (want %d), the workflow at revision %d "+
					"(want %d) and appended %d task changes, want none: a write that moves no readiness appends no event", got, moved,
					revision, before, appended)
			}
		})
	}
}
