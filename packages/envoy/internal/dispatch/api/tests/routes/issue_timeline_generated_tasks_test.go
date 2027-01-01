//go:build testhooks

package routes_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestIssueTimelineIncludesUnmarkedCutoverTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const instructions = "Use the pinned input.\n\nInclude the exact revision."
	document := rig.IssueDocument(t, rig.Issue.Key, "plan.md", instructions+"\n")
	importID, planID, attemptID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-retained-timeline-implementer")
	input := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": document.ID, "version": 1, "tasks": []map[string]any{
				{"id": "default", "role": "implementer", "text": instructions},
			}},
		"attempts": []map[string]any{{"id": attemptID, "task": "default", "team_run": uuid.NewString(), "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": uuid.NewString(),
				"placement": map[string]any{"workspace": "issue", "place_key": "default/default"}}}}},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input), importID, planID, 1)
	workflow := apitest.DecodeBody[report.TaskWorkflow](t, apitest.WantStatus(t, "read the imported workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if len(workflow.Tasks) != 1 || workflow.Tasks[0].Key != "default/default" || workflow.Tasks[0].Attempt != attemptID {
		t.Fatalf("Legion must select the imported task and attempt, got %+v", workflow.Tasks)
	}
	checkDefault := func(stage string, answer timelineTestAnswer) {
		t.Helper()
		task := timelineTaskByKey(t, answer, "default")
		if !task.InPlan || task.Label != "Use the pinned input." || len(task.Runs) != 1 || task.Runs[0].Session != worker.Token {
			t.Errorf("%s: want the generated task in the plan with its first instruction line and retained run, got %+v", stage, task)
		}
	}
	before := timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice")
	checkDefault("no blocks", before)
	if len(before.Tasks) != 1 {
		t.Errorf("want only the generated task before the document has blocks, got %+v", before.Tasks)
	}

	if latest := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", instructions+"\n\n:::plan_task{#proof}\nWrite the proof.\n:::\n"); latest.ID != document.ID {
		t.Fatalf("adding a plan block made document %s, want a new version of %s", latest.ID, document.ID)
	}
	after := timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice")
	checkDefault("one document block beside it", after)
	if len(after.Tasks) != 2 || after.Tasks[0].Key != "proof" || !after.Tasks[0].InPlan || after.Tasks[1].Key != "default" {
		t.Errorf("want the current document block followed by the generated task, got %+v", after.Tasks)
	}
}

func TestIssueTimelineUsesIssueTitleForGeneratedTaskWithoutInstructions(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name     string
		document bool
	}{{"unmarked document", true}, {"no document", false}} {
		t.Run(fixture.name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			issue := tour.Issue(t)
			if fixture.document {
				tour.IssueDocument(t, issue.Key, "plan.md", "# Unmarked plan\n")
			}
			tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
				"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})
			timelineRun(t, tour, issue, "default", "default-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), nil)
			task := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "default")
			if !task.InPlan || task.Label != "A toured issue" || len(task.Runs) != 1 {
				t.Fatalf("want the generated task labelled from the issue, got %+v", task)
			}
		})
	}
}

func TestIssueTimelineLabelsMultipleGeneratedTasksFromHistoryAndKeys(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", "# Unmarked plan\n")
	tasks := []map[string]any{
		{"id": "review", "steps": []string{"reviewer"}},
		{"id": "build", "steps": []string{"implementer"}},
	}
	old := tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1, "tasks": tasks})
	apitest.SeedExec(t, tour.Database, "keep instructions on the earlier plan only", `
		update workflow_tuples
		set to_id = jsonb_set(to_id::jsonb, '{0,text}', to_jsonb('Review the widget'::text), true)::text
		where from_kind = 'plan' and from_id = $1 and kind = $2 and asserted`, old.ID, workflowstore.AttributeTasks)
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 2, "tasks": tasks})

	answer := timelineAnswer(t, tour, issue.Key, "alice")
	review, build := timelineTaskByKey(t, answer, "review"), timelineTaskByKey(t, answer, "build")
	if len(answer.Tasks) != 2 || !review.InPlan || !build.InPlan || review.Label != "Review the widget" || build.Label != "build" {
		t.Fatalf("want the recorded label and the unlabelled task's key, got %+v", answer.Tasks)
	}
}

func TestIssueTimelineOpensWithUnreadableOlderPlanVersion(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	doc := tour.IssueDocument(t, issue.Key, "plan.md", "# Earlier plan\n")
	testserver.UploadIssueDocument(t, tour.Handler, issue.Key, "plan.md", ":::plan_task{#notes}\nWrite the notes\n:::\n")
	apitest.SeedExec(t, tour.Database, "keep a corrupt delta for version one", `
		with form as (
			insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
			select v.id, 2, 2, '{}'::jsonb, decode(repeat('00', 32), 'hex'), 1
			from artifact_versions v where v.artifact_id = $1 and v.number = 1
			on conflict (version_id) do update set text_form = excluded.text_form, delta_base = excluded.delta_base,
				delta = excluded.delta, text_sha256 = excluded.text_sha256, text_length = excluded.text_length
			returning version_id
		)
		update artifact_versions v set markdown = null, content = null from form where v.id = form.version_id`, doc.ID)
	if _, err := versions.Text(t.Context(), tour.Database.Pool, doc.ID, 1); !errors.Is(err, versions.ErrCorruptVersion) {
		t.Fatalf("reading the version seeded with a corrupt delta returned %v", err)
	}
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})
	timelineRun(t, tour, issue, "default", "default-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), nil)
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	notes, work := timelineTaskByKey(t, answer, "notes"), timelineTaskByKey(t, answer, "default")
	if len(answer.Tasks) != 2 || !notes.InPlan || work.InPlan || len(work.Runs) != 1 {
		t.Fatalf("want the current block with the unverified task in history, got %+v", answer.Tasks)
	}
}
