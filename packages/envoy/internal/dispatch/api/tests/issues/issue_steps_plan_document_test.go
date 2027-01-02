//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type stepsDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

type stepsDocumentRun struct {
	ID           string          `json:"id"`
	Task         string          `json:"task"`
	PlanDocument json.RawMessage `json:"plan_document"`
}

type stepsDocumentTask struct {
	Task     string             `json:"task"`
	Document json.RawMessage    `json:"document"`
	Steps    []stepsDocumentRun `json:"steps"`
}

func requireStepsDocument(t *testing.T, label string, raw json.RawMessage, want *stepsDocument) {
	t.Helper()
	if len(raw) == 0 {
		t.Errorf("%s is absent, want %v", label, want)
		return
	}
	var got *stepsDocument
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Errorf("%s = %s: %v", label, raw, err)
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %s, want %+v", label, raw, want)
	}
}

func TestIssueStepsNameEachRunsPlanDocument(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Plans of runs")
	artifact, firstPlan := uuid.NewString(), uuid.NewString()
	daemon := apitest.DaemonSessionOf("LEG")
	plan := func(id string, generation, version int, taskIDs ...string) {
		t.Helper()
		tasks := make([]map[string]any, 0, len(taskIDs))
		for _, id := range taskIDs {
			tasks = append(tasks, map[string]any{"id": id, "steps": []string{"implementer"}})
		}
		apitest.PutPlanRecordOK(t, handler, issue, id, map[string]any{"actor": daemon, "generation": generation,
			"source": "owner", "artifact_id": artifact, "version": version, "tasks": tasks})
	}
	beforePlan := apitest.DatabaseClock(t, database)
	apitest.AwaitDatabasePast(t, database, beforePlan)
	plan(firstPlan, 1, 3, "t1")
	firstAt := apitest.DatabaseClock(t, database)
	first := apitest.StartRun(t, handler, "LEG", issue, "t1", "implementer", 1, 1, firstAt)
	unplanned := apitest.StartRun(t, handler, "LEG", issue, "removed", "implementer", 1, 1, firstAt)
	early := apitest.StartRun(t, handler, "LEG", issue, "t1", "implementer", 1, 1, beforePlan)
	apitest.AwaitDatabasePast(t, database, firstAt)
	plan(firstPlan, 1, 5, "t1")
	secondAt := apitest.DatabaseClock(t, database)
	second := apitest.StartRun(t, handler, "LEG", issue, "t1", "implementer", 1, 1, secondAt)
	plan(uuid.NewString(), 2, 7, "t1", "t2")
	third := apitest.StartRun(t, handler, "LEG", issue, "t1", "implementer", 1, 2, apitest.DatabaseClock(t, database))

	wantRuns := map[string]*stepsDocument{
		early: nil, first: {artifact, 3}, unplanned: {artifact, 3},
		second: {artifact, 5}, third: {artifact, 7},
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read steps: %d %s", response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Tasks []stepsDocumentTask `json:"tasks"`
	}](t, response)
	if len(read.Tasks) != 3 {
		t.Fatalf("tasks = %+v, want t1, t2 and removed", read.Tasks)
	}
	seen := map[string]bool{}
	seenTasks := map[string]bool{}
	for _, task := range read.Tasks {
		seenTasks[task.Task] = true
		switch task.Task {
		case "t1", "t2":
			requireStepsDocument(t, "task "+task.Task+" document", task.Document, &stepsDocument{artifact, 7})
		case "removed":
			requireStepsDocument(t, "removed task document", task.Document, nil)
		default:
			t.Errorf("unexpected task %q", task.Task)
		}
		for _, run := range task.Steps {
			document, ok := wantRuns[run.ID]
			if !ok {
				t.Errorf("unexpected run %q", run.ID)
				continue
			}
			seen[run.ID] = true
			requireStepsDocument(t, "run "+run.ID+" plan_document", run.PlanDocument, document)
		}
	}
	if len(seenTasks) != 3 || !seenTasks["t1"] || !seenTasks["t2"] || !seenTasks["removed"] {
		t.Errorf("tasks seen = %v, want t1, t2 and removed", seenTasks)
	}
	if len(seen) != len(wantRuns) {
		t.Errorf("runs seen = %v, want %v", seen, wantRuns)
	}

	defaults := apitest.CreateIssue(t, handler, map[string]any{"project": "LEG", "title": "Default plan"}, "alice").Key
	defaultPlanID := uuid.NewString()
	apitest.PutPlanRecordOK(t, handler, defaults, defaultPlanID, apitest.DefaultPlanBody(daemon, 1))
	defaultAt := apitest.DatabaseClock(t, database)
	defaultRun := apitest.StartRun(t, handler, "LEG", defaults, "default", "planner", 1, 1, defaultAt)
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+defaults+"/runs", nil, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("read default steps: %d %s", answer.Code, answer.Body.String())
	}
	defaultRead := apitest.DecodeBody[struct {
		Tasks []stepsDocumentTask `json:"tasks"`
		Runs  []stepsDocumentRun  `json:"runs"`
	}](t, answer)
	if len(defaultRead.Tasks) != 1 || len(defaultRead.Runs) != 1 || defaultRead.Runs[0].Task != defaultRead.Tasks[0].Task {
		t.Fatalf("default tasks and runs = %+v", defaultRead)
	}
	requireStepsDocument(t, "default task document", defaultRead.Tasks[0].Document, nil)
	requireStepsDocument(t, "default run plan_document", defaultRead.Runs[0].PlanDocument, nil)

	t.Run("default run after owner plan", func(t *testing.T) {
		apitest.AwaitDatabasePast(t, database, defaultAt)
		apitest.PutPlanRecordOK(t, handler, defaults, defaultPlanID, map[string]any{"actor": daemon, "generation": 1,
			"source": "owner", "artifact_id": artifact, "version": 1,
			"tasks": []map[string]any{{"id": "t1", "steps": []string{"implementer"}}}})
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+defaults+"/steps", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read steps after owner plan: %d %s", response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[struct {
			Items []stepsDocumentRun `json:"items"`
		}](t, response)
		if len(page.Items) != 1 || page.Items[0].ID != defaultRun {
			t.Fatalf("runs after owner plan = %+v, want run %s", page.Items, defaultRun)
		}
		requireStepsDocument(t, "default run plan_document after owner plan", page.Items[0].PlanDocument, nil)
	})

	for _, route := range []string{"step-tasks", "steps"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v2/issues/%s/%s", issue, route), nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("read v2 %s: %d %s", route, response.Code, response.Body.String())
			continue
		}
		if route == "step-tasks" {
			page := apitest.DecodeBody[struct {
				Items []stepsDocumentTask `json:"items"`
			}](t, response)
			if !reflect.DeepEqual(page.Items, read.Tasks) {
				t.Errorf("v2 tasks = %+v, want %+v", page.Items, read.Tasks)
			}
		} else {
			page := apitest.DecodeBody[struct {
				Items []stepsDocumentRun `json:"items"`
			}](t, response)
			if len(page.Items) != len(wantRuns) {
				t.Errorf("v2 runs = %+v, want %d", page.Items, len(wantRuns))
			}
			for _, run := range page.Items {
				document, ok := wantRuns[run.ID]
				if !ok {
					t.Errorf("unexpected v2 run %q", run.ID)
					continue
				}
				requireStepsDocument(t, "v2 run "+run.ID+" plan_document", run.PlanDocument, document)
			}
		}
	}
}

func TestIssueStepsRunWithoutStartTakesItsGenerationsNewestPlan(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Run with no start")
	artifact, node := uuid.NewString(), uuid.NewString()
	daemon := apitest.DaemonSessionOf("LEG")
	for _, version := range []int{3, 5} {
		apitest.PutPlanRecordOK(t, handler, issue, node, map[string]any{"actor": daemon, "generation": 1, "source": "owner",
			"artifact_id": artifact, "version": version, "tasks": []map[string]any{{"id": "t1", "steps": []string{"implementer"}}}})
	}
	apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{"actor": daemon, "generation": 2, "source": "owner",
		"artifact_id": artifact, "version": 7, "tasks": []map[string]any{{"id": "t1", "steps": []string{"implementer"}}}})
	id := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, id, map[string]any{"actor": daemon, "task": "t1", "step": 1, "kind": "step", "role": "implementer", "generation": 1})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/runs", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read steps: %d %s", response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Tasks []stepsDocumentTask `json:"tasks"`
		Runs  []stepsDocumentRun  `json:"runs"`
	}](t, response)
	if len(read.Tasks) != 1 || len(read.Runs) != 1 || read.Runs[0].Task != read.Tasks[0].Task {
		t.Fatalf("tasks and runs = %+v", read)
	}
	requireStepsDocument(t, "run without start plan_document", read.Runs[0].PlanDocument, &stepsDocument{artifact, 5})
}
