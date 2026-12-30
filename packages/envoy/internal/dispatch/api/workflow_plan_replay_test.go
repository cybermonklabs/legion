package api

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

//nolint:paralleltest // the initial document creates staged attributes with the process-wide test switch.
func TestReplayingAnAuthoredTaskPlanLeavesItsAttemptAndEventUnchanged(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	doc := seedPlanWithStagedAttributes(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#work role=\"implementer\"}\nImplement the change.\n:::\n")
	planID := uuid.NewString()
	href := "/plans/" + planID
	body := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": false}},
	}
	before := rig.snapshot(t)
	if len(before.Plan.Tasks) != 0 || len(before.Attempts) != 0 || len(planEventsOf(t, rig.database, rig.issue.Key)) != 0 {
		t.Fatalf("expected a new issue with no selected plan, attempt, or plan event: %+v", before)
	}
	write := func() model.PlanRecord {
		t.Helper()
		return decodeBody[model.PlanRecord](t, wantStatus(t, "select the authored plan",
			rig.call(t, http.MethodPut, href, rig.daemon, body), http.StatusOK))
	}
	first := write()
	if first.ID != planID || first.ArtifactID == nil || *first.ArtifactID != doc.ID || first.Version == nil || *first.Version != 1 ||
		len(first.Tasks) != 1 || first.Tasks[0].ID != "work" || first.Tasks[0].BlockID == "" {
		t.Fatalf("first selection = %+v, want document %s version 1 with one stable work task", first, doc.ID)
	}
	events := planEventsOf(t, rig.database, rig.issue.Key)
	if len(events) != 1 || !reflect.DeepEqual(events[0].Record.PlanRecord, first) {
		t.Fatalf("first selection recorded %+v, want one event for the selected plan", events)
	}
	fixture := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	slot := taskSlotIn(t, fixture.workflow(t), "work")
	if slot.Key != first.Tasks[0].BlockID || !slot.Ready {
		t.Fatalf("selected task slot = %+v, want the ready authored block %s", slot, first.Tasks[0].BlockID)
	}
	attempt := takeGeneratedRolesTask(t, fixture, slot)
	standing := fixture.workflow(t)
	if len(standing.Attempts) != 1 || standing.Attempts[0].ID != attempt || standing.Attempts[0].TaskKey != slot.Key ||
		taskSlotIn(t, standing, "work").Attempt != attempt {
		t.Fatalf("taking work stored %+v, want its one current attempt %s for %s", standing.Attempts, attempt, slot.Key)
	}
	rowVersions := func() [2]string {
		t.Helper()
		var versions [2]string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select s.xmin::text, a.xmin::text
			from workflow_task_slots s join workflow_task_attempts a on a.issue_key = s.issue_key and a.id = s.attempt
			where s.issue_key = $1 and s.task_key = $2 and a.id = $3::uuid`, rig.issue.Key, slot.Key, attempt).
			Scan(&versions[0], &versions[1]); err != nil {
			t.Fatalf("read the current slot and attempt rows for %s: %v", attempt, err)
		}
		return versions
	}
	firstRows := rowVersions()

	if again := write(); !reflect.DeepEqual(again, first) {
		t.Fatalf("repeated selection = %+v, want the original %+v", again, first)
	}
	if after := fixture.workflow(t); !reflect.DeepEqual(after, standing) {
		t.Fatalf("repeated selection changed the workflow: before %+v, after %+v", standing, after)
	}
	if after := planEventsOf(t, rig.database, rig.issue.Key); !reflect.DeepEqual(after, events) {
		t.Fatalf("repeated selection changed committed plan events: before %+v, after %+v", events, after)
	}
	if after := rowVersions(); after != firstRows {
		t.Fatalf("repeated selection rewrote the current slot or attempt: before %v, after %v", firstRows, after)
	}
}
