//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// The owner's later plan version that changes the agent, model and text of the running
// implementer's task is selected. The running attempt keeps the definition it was granted with,
// the edit starts no second attempt or launch, and the task's next attempt runs the changed task.
func TestAVersionThatChangesARunningTaskAppliesAtItsNextAttempt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const firstText, changedText = "Build the widget.", "Build the widget and its manual."
	document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#work}\n"+firstText+"\n:::\n", ":::plan_task{#work}\n"+changedText+"\n:::\n")
	plan := "/plans/" + uuid.NewString()
	version := func(n int, agent, model, text string) map[string]any {
		return map[string]any{"source": "owner", "generation": 1, "artifact_id": document, "version": n,
			"tasks": []map[string]any{{"id": "work", "role": "implementer", "agent": agent, "model": model, "text": text}}}
	}
	apitest.WantStatus(t, "select version 1", rig.Call(t, http.MethodPut, plan, rig.Daemon, version(1, "impl-a", "model-a", firstText)), http.StatusOK)
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	team := uuid.NewString()
	attempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, read(), "work"), team)
	worker := rig.Worker(t, "session-running-edit")
	binding := rig.Confirm(t, attempt, team, worker)
	before := read()

	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select version 2, which changes the running task",
		rig.Call(t, http.MethodPut, plan, rig.Daemon, version(2, "impl-b", "model-b", changedText)), http.StatusOK))
	if selected.Version == nil || *selected.Version != 2 {
		t.Fatalf("the selected plan = %+v, want version 2", selected)
	}

	after := read()
	slot := apitest.TaskSlotIn(t, after, "work")
	running := apitest.TaskAttemptIn(t, after, attempt)
	definition := running.Definition
	if slot.Attempt != attempt || !running.Current || definition.Agent != "impl-a" || definition.Model != "model-a" || definition.Text != firstText {
		t.Fatalf("after version 2 the task holds attempt %s and the attempt is current=%t with agent %q, model %q and text %q; "+
			"want attempt %s current with version 1's agent impl-a, model model-a and text %q", slot.Attempt, running.Current,
			definition.Agent, definition.Model, definition.Text, attempt, firstText)
	}
	launch := running.LatestLaunch()
	if len(after.Attempts) != len(before.Attempts) || len(running.Launches) != 1 || launch == nil || launch.Retired || launch.Session != worker.Token {
		t.Fatalf("version 2 left %d attempts (before %d) and the launches %+v, want no new attempt and launch 1 of %s still bound",
			len(after.Attempts), len(before.Attempts), running.Launches, worker.Token)
	}
	apitest.WantStatus(t, "no second take of the running task after the edit", rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", rig.Daemon,
		apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	apitest.WantStatus(t, "the running launch is confirmed again at the changed revision", rig.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": slot.ReadinessRevision,
		}), http.StatusOK)

	closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "close the running attempt",
		rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/release/close", rig.Daemon, report.TaskCloseInput{TeamRun: team, Attempt: attempt}), http.StatusOK))
	apitest.WantStatus(t, "release it once its launch ended", rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/release/open", rig.Daemon,
		report.TaskOpenInput{TeamRun: team, ReleaseID: closed.ReleaseID, Ended: []report.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}}), http.StatusOK)
	next := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, read(), "work"), team)
	later := apitest.TaskAttemptIn(t, read(), next)
	if next == attempt || later.Previous != attempt || later.Definition.Agent != "impl-b" || later.Definition.Model != "model-b" ||
		later.Definition.Text != changedText {
		t.Fatalf("the next attempt %s follows %q with agent %q, model %q and text %q; want it to follow %s with version 2's agent impl-b, model model-b and text %q",
			next, later.Previous, later.Definition.Agent, later.Definition.Model, later.Definition.Text, attempt, changedText)
	}
}
