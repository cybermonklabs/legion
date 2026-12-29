package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestDirectStopKeepsTheOriginalBindingAndStepOfAContinuedLaunch(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	issue := rig.issue.Key
	team, plan, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
	original := map[string]any{
		"import_id": imported,
		"plan": map[string]any{"id": plan, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false},
				{"id": "default", "role": "tester", "type": "testing", "merges": false}}},
		"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, original), imported, plan, 1)
	worker := rig.worker(t, "session-0123456789abcdef")
	const agent = "legion-leg-leg-1-tester"
	namespace := uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))
	run := uuid.NewSHA1(namespace, []byte(issue+"/1/default/step/2/1")).String()
	rig.writeStep(t, rig.issue, run, withFields(implementerStart(daemonSessionOf(legionProjectOf(issue))),
		map[string]any{"role": "tester", "type": "testing", "agent": agent}))
	binding := uuid.NewString()
	launchPath := "/runs/" + run + "/launches/1"
	wantStatus(t, "bind the original positional run before its continuation", rig.call(t, http.MethodPut, launchPath, rig.daemon,
		report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	at := time.Now().UTC().Truncate(time.Microsecond)
	end := report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &at}
	wantStatus(t, "a binding alone does not authorize task execution on an ordinary positional run",
		rig.call(t, http.MethodPut, launchPath+"/execution", rig.daemon, end), http.StatusNotFound)

	continuation := map[string]any{"import_id": imported, "plan_id": plan, "generation": 1, "start": 1,
		"attempt": map[string]any{"id": run, "task": "default", "team_run": team, "current": true, "role": "tester", "type": "testing",
			"legacy_task": "default", "legacy_place": 2, "started_at": stepStart,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding, "agent_key": agent,
				"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue, "revision": taskWorkflowHead}}}}}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import/continuation", rig.daemon, continuation), imported, plan, 1)
	readStep := func() model.StepRecord {
		t.Helper()
		res := decodeBody[page[model.StepRecord]](t, wantStatus(t, "read the mounted steps projection",
			rig.call(t, http.MethodGet, "/steps", tourPerson("alice"), nil), http.StatusOK))
		if len(res.Items) != 1 || res.Items[0].ID != run || res.Items[0].Step != 2 || res.Items[0].Role != "tester" {
			t.Fatalf("steps = %+v, want exactly the original positional tester row", res.Items)
		}
		return res.Items[0]
	}
	if step := readStep(); step.Result != "" || step.EndedAt != nil {
		t.Fatalf("the continued positional run is prematurely ended: %+v", step)
	}
	wantStatus(t, "stop the continued exact attempt", rig.call(t, http.MethodPost, "/tasks/default/release/stop", rig.daemon,
		report.TaskCloseInput{TeamRun: team, Attempt: run}), http.StatusOK)
	wrong := end
	wrong.BindingID = uuid.NewString()
	wantStatus(t, "refuse a different binding of the continued attempt",
		rig.call(t, http.MethodPut, launchPath+"/execution", rig.daemon, wrong), http.StatusConflict)
	wantStatus(t, "record actual process end on the original binding",
		rig.call(t, http.MethodPut, launchPath+"/execution", rig.daemon, end), http.StatusOK)
	after := *readDependencyWorkflow(t, rig).TaskWorkflow
	launch := directStopTestLaunch(t, after, run)
	if !launch.Retired || launch.EndResult != "stopped" || launch.Session != worker.Token || launch.EndedAt == nil || !launch.EndedAt.Equal(at) {
		t.Fatalf("the original launch did not settle as stopped: %+v", launch)
	}
	if slot := taskSlotIn(t, after, "default"); slot.Attempt != run || slot.ClosedAt == nil || len(after.Attempts) != 2 {
		t.Fatalf("stop changed the continued attempt or created work: slot %+v, %d attempts", slot, len(after.Attempts))
	}
	if step := readStep(); step.Result != "stopped" || step.EndedAt == nil || !step.EndedAt.Equal(at) {
		t.Fatalf("the original positional row hid the stopped result: %+v", step)
	}
}
