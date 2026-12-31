//go:build testhooks

package rest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func removeQualifiedNeedFixtureProcess(t *testing.T, database *store.Store, instance string) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1::uuid`, instance)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deregister fixture process %s: %v, %d rows", instance, err, tag.RowsAffected())
	}
}

func seedHeldQualifiedNeed(t *testing.T, database *store.Store, consumer, producer testserver.DependencyPlanIssue) {
	t.Helper()
	source, err := workflowstore.NewestPlan(t.Context(), database.Pool, producer.Issue.Key)
	if err != nil || source == nil || len(source.Tasks) != 1 || source.Tasks[0].ID != "work" {
		t.Fatalf("read the fixture producer %s's work task: %+v, %v", producer.Issue.Key, source, err)
	}
	tag, err := database.Pool.Exec(t.Context(), `
		update workflow_nodes
		set attributes = jsonb_set(attributes, '{tasks,0,qualified_needs}', jsonb_build_array(
			jsonb_build_object('reference', $2::text, 'issue', $3::text, 'task_key', $4::text)))
		where kind = 'plan' and id = $1 and attributes #>> '{tasks,0,id}' = 'work'`,
		consumer.Plan, producer.Need("work"), producer.Issue.Key, source.Tasks[0].TaskKey())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the held need of %s in plan %s: %v, %d rows", consumer.Issue.Key, consumer.Plan, err, tag.RowsAffected())
	}
}

const missingQualifiedNeedActivation = "the deployment has not confirmed that every Dispatch process"

// A schema-27 plan writer adds no qualified need while an earlier process serves. Its departure
// alone still leaves the gate closed. After certification, the same selection is taken.
//
//nolint:paralleltest // it installs a process-wide document writer schema.
func TestPlanSelectionAddsNoNeedIntoAnotherIssueWhileAnEarlierBuildServes(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	producer := testserver.NewDependencyPlanIssue(t, tour, "work")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "work")
	apitest.UseQualifiedNeedWriterSchema(t, 27)
	earlier := apitest.RegisterQualifiedNeedFixtureProcess(t, tour.Database, 22)
	candidate := uuid.NewString()
	task := apitest.GraphTask("work", producer.Need("work"))

	refused := tour.Serve(consumer.Selection(t, candidate, 2, task))
	apitest.AssertPlanDependencyRefusal(t, refused, producer.Need("work"))
	apitest.AssertPlanDependencyRefusal(t, refused, missingQualifiedNeedActivation)
	consumer.AssertSelected(t, consumer.Plan)

	captured := []string{earlier}
	fence := apitest.BeginQualifiedNeedFixtureActivation(t, tour.Database, captured)
	removeQualifiedNeedFixtureProcess(t, tour.Database, earlier)
	apitest.AssertPlanDependencyRefusal(t, tour.Serve(consumer.Selection(t, candidate, 2, task)), missingQualifiedNeedActivation)
	apitest.FinishQualifiedNeedFixtureActivation(t, tour.Database, fence, captured)
	apitest.WantStatus(t, "select the same need after the fixture fleet is certified",
		tour.Serve(consumer.Selection(t, candidate, 2, task)), http.StatusOK)
	consumer.AssertSelected(t, candidate)
}

// A selection that keeps a need into another issue the selected plan already holds is taken while a
// process below 25 serves: the stored edge is not new. A need it adds beside that one is refused.
//
//nolint:paralleltest // it installs a process-wide document writer schema.
func TestPlanSelectionKeepsAHeldNeedIntoAnotherIssueWhileAnEarlierBuildServes(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	producer := testserver.NewDependencyPlanIssue(t, tour, "work")
	other := testserver.NewDependencyPlanIssue(t, tour, "work")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "work")
	apitest.UseQualifiedNeedWriterSchema(t, 27)
	apitest.RegisterQualifiedNeedFixtureProcess(t, tour.Database, 22)
	seedHeldQualifiedNeed(t, tour.Database, consumer, producer)
	candidate := consumer.Plan
	task := apitest.GraphTask("work", producer.Need("work"))
	apitest.EditToVersion(t, tour.Handler, consumer.Issue.Document, 2, map[string]any{
		"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
	})
	apitest.WantStatus(t, "select a later version that keeps the held need",
		tour.Serve(consumer.VersionSelection(t, candidate, 1, 2, task)), http.StatusOK)
	consumer.AssertSelectedVersion(t, 2)

	added := tour.Serve(consumer.VersionSelection(t, candidate, 1, 2, apitest.GraphTask("work", producer.Need("work"), other.Need("work"))))
	apitest.AssertPlanDependencyRefusal(t, added, other.Need("work"))
	apitest.AssertPlanDependencyRefusal(t, added, missingQualifiedNeedActivation)
	consumer.AssertSelectedVersion(t, 2)
}

// A qualified take waits for fleet certification and writes no attempt while waiting.
// Independent work can start immediately. After certification, the same take is granted.
func TestTaskTakeNeedingAnotherIssueWaitsForEveryProcessToReadPlanNeeds(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	producer := testserver.NewDependencyPlanIssue(t, tour, "work")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "work", "independent")
	source := apitest.GraphTask("work")
	source["repository"] = "example/producer"
	apitest.WantStatus(t, "select the producer's repository", tour.Serve(producer.Selection(t, uuid.NewString(), 2, source)), http.StatusOK)
	earlier := apitest.RegisterQualifiedNeedFixtureProcess(t, tour.Database, 24)
	seedHeldQualifiedNeed(t, tour.Database, consumer, producer)
	team := uuid.NewString()
	take := func(rig testserver.DependencyPlanIssue, taskID, request string) *http.Request {
		t.Helper()
		body := apitest.TakeTaskBody(team, request, rig.Revision(t, taskID))
		for _, slot := range testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig).Tasks {
			if slot.ID == taskID && !slot.Cancelled && len(slot.DependencyInputs) != 0 {
				body["dependency_inputs"] = slot.DependencyInputs
			}
		}
		return rig.RequestFor(t, http.MethodPost, "/tasks/"+testserver.SelectedDependencyTaskPath(t, rig, taskID)+"/take", rig.Daemon, body)
	}
	prerequisite := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the producer's work",
		tour.Serve(take(producer, "work", uuid.NewString())), http.StatusOK))
	worker := producer.Worker(t, "session-fleet-source")
	binding := producer.Confirm(t, prerequisite.Attempt, team, worker)
	apitest.WantStatus(t, "report the producer's result", producer.Submit(t, prerequisite.Attempt, binding, worker,
		report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	attempts := func() int {
		t.Helper()
		var count int
		if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_attempts where issue_key = $1`,
			consumer.Issue.Key).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	before := attempts()
	request := uuid.NewString()
	refused := tour.Serve(take(consumer, "work", request))
	if refused.Code != http.StatusServiceUnavailable || !strings.Contains(refused.Body.String(), "TASK_TAKE_FLEET_BEHIND") ||
		!strings.Contains(refused.Body.String(), missingQualifiedNeedActivation) {
		t.Fatalf("take of the waiter before fleet certification = %d %s, want 503 TASK_TAKE_FLEET_BEHIND naming %q",
			refused.Code, refused.Body.String(), missingQualifiedNeedActivation)
	}
	if after := attempts(); after != before {
		t.Fatalf("the refused take left %d attempts of %s, want %d", after, consumer.Issue.Key, before)
	}
	apitest.WantStatus(t, "take independent work beside the earlier process",
		tour.Serve(take(consumer, "independent", uuid.NewString())), http.StatusOK)

	captured := []string{earlier}
	fence := apitest.BeginQualifiedNeedFixtureActivation(t, tour.Database, captured)
	removeQualifiedNeedFixtureProcess(t, tour.Database, earlier)
	apitest.FinishQualifiedNeedFixtureActivation(t, tour.Database, fence, captured)
	apitest.WantStatus(t, "send the same take after the fixture fleet is certified", tour.Serve(take(consumer, "work", request)), http.StatusOK)
}
