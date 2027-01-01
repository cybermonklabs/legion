//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestReplayingAnAuthoredTaskPlanLeavesItsAttemptAndEventUnchanged(t *testing.T) {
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

func TestARacingReplacedArchitectDecidesNothingAndTheCurrentDecisionCommitsOnce(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source's plan task",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if workflow.PlanCustody == nil {
		t.Fatalf("missing the source's plan task: %+v", workflow)
	}
	apitest.WantStatus(t, "the holding team takes the source's plan task",
		source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon, apitest.OutsideTaskTakeBody(
			holder.Issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK)
	replaced := holder.Worker(t, "session-architect")
	apitest.WantStatus(t, "replace the holding team's architect",
		holder.Call(t, http.MethodPut, "/role-holder-session-set", holder.Daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": "session-architect-new"}},
		}), http.StatusOK)
	current := holder.Worker(t, "session-architect-new")
	selection := func(generation int, task string) map[string]any {
		return map[string]any{"source": "default", "generation": generation, "tasks": []map[string]any{
			{"id": "work", "role": "implementer"}, apitest.GraphTester(task, "work"),
		}}
	}

	var href string
	var body map[string]any
	var receipt model.PlanRecord
	for round := range 8 {
		href, body = "/plans/"+uuid.NewString(), selection(round+2, fmt.Sprintf("current-%d", round))
		requests := []*http.Request{
			source.RequestFor(t, http.MethodPut, href, current, body),
			source.RequestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), replaced, selection(round+2, fmt.Sprintf("replaced-%d", round))),
		}
		committed := len(apitest.PlanEventsOf(t, source.Database, source.Issue.Key))
		answers := make([]*httptest.ResponseRecorder, len(requests))
		start := make(chan struct{})
		var sent sync.WaitGroup
		for i, request := range requests {
			sent.Go(func() {
				<-start
				answers[i] = source.Serve(request)
			})
		}
		close(start)
		sent.Wait()
		apitest.WantStatus(t, "the replaced architect cannot decide the plan", answers[1], http.StatusForbidden)
		receipt = apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "the current architect decides the plan", answers[0], http.StatusOK))
		if events := apitest.PlanEventsOf(t, source.Database, source.Issue.Key)[committed:]; len(events) != 1 ||
			!reflect.DeepEqual(events[0].Record.PlanRecord, receipt) {
			t.Fatalf("round %d committed plan events %+v, want only the current architect's %+v", round, events, receipt)
		}
	}

	events := apitest.PlanEventsOf(t, source.Database, source.Issue.Key)
	again := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "replay the current architect's decision under its key",
		source.Call(t, http.MethodPut, href, current, body), http.StatusOK))
	if !reflect.DeepEqual(again, receipt) {
		t.Fatalf("replayed decision answered %+v, want the original receipt %+v", again, receipt)
	}
	if after := apitest.PlanEventsOf(t, source.Database, source.Issue.Key); !reflect.DeepEqual(after, events) {
		t.Fatalf("replayed decision changed committed plan events: before %+v, after %+v", events, after)
	}
}
