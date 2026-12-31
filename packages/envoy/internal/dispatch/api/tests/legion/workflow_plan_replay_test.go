//go:build testhooks

package legion_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // it makes the process create what the manifest stages (pmdoc.CreateStagedForTest).
func TestReplayingAnAuthoredTaskPlanLeavesItsAttemptAndEventUnchanged(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewTaskWorkflowRig(t)
	doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#work role=\"implementer\"}\nImplement the change.\n:::\n")
	planID := uuid.NewString()
	href := "/plans/" + planID
	body := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": false}},
	}
	before := rig.Snapshot(t)
	if len(before.Plan.Tasks) != 0 || len(before.Attempts) != 0 || len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)) != 0 {
		t.Fatalf("expected a new issue with no selected plan, attempt, or plan event: %+v", before)
	}
	write := func() model.PlanRecord {
		t.Helper()
		return apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the authored plan",
			rig.Call(t, http.MethodPut, href, rig.Daemon, body), http.StatusOK))
	}
	first := write()
	if first.ID != planID || first.ArtifactID == nil || *first.ArtifactID != doc.ID || first.Version == nil || *first.Version != 1 ||
		len(first.Tasks) != 1 || first.Tasks[0].ID != "work" || first.Tasks[0].BlockID == "" {
		t.Fatalf("first selection = %+v, want document %s version 1 with one stable work task", first, doc.ID)
	}
	events := apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)
	if len(events) != 1 || !reflect.DeepEqual(events[0].Record.PlanRecord, first) {
		t.Fatalf("first selection recorded %+v, want one event for the selected plan", events)
	}
	fixture := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	slot := apitest.TaskSlotIn(t, fixture.Workflow(t), "work")
	if slot.Key != first.Tasks[0].BlockID || !slot.Ready {
		t.Fatalf("selected task slot = %+v, want the ready authored block %s", slot, first.Tasks[0].BlockID)
	}
	attempt := testserver.TakeGeneratedRolesTask(t, fixture, slot)
	standing := fixture.Workflow(t)
	if len(standing.Attempts) != 1 || standing.Attempts[0].ID != attempt || standing.Attempts[0].TaskKey != slot.Key ||
		apitest.TaskSlotIn(t, standing, "work").Attempt != attempt {
		t.Fatalf("taking work stored %+v, want its one current attempt %s for %s", standing.Attempts, attempt, slot.Key)
	}
	rowVersions := func() [2]string {
		t.Helper()
		var versions [2]string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select s.xmin::text, a.xmin::text
			from workflow_task_slots s join workflow_task_attempts a on a.issue_key = s.issue_key and a.id = s.attempt
			where s.issue_key = $1 and s.task_key = $2 and a.id = $3::uuid`, rig.Issue.Key, slot.Key, attempt).
			Scan(&versions[0], &versions[1]); err != nil {
			t.Fatalf("read the current slot and attempt rows for %s: %v", attempt, err)
		}
		return versions
	}
	firstRows := rowVersions()

	if again := write(); !reflect.DeepEqual(again, first) {
		t.Fatalf("repeated selection = %+v, want the original %+v", again, first)
	}
	if after := fixture.Workflow(t); !reflect.DeepEqual(after, standing) {
		t.Fatalf("repeated selection changed the workflow: before %+v, after %+v", standing, after)
	}
	if after := apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key); !reflect.DeepEqual(after, events) {
		t.Fatalf("repeated selection changed committed plan events: before %+v, after %+v", events, after)
	}
	if after := rowVersions(); after != firstRows {
		t.Fatalf("repeated selection rewrote the current slot or attempt: before %v, after %v", firstRows, after)
	}
}
