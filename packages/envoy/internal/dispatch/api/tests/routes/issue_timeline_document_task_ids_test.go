//go:build testhooks

package routes_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestIssueTimelineGivesABlockOfAnotherDocumentWithATaskIDNoTaskOfItsOwn(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	plan := tour.IssueDocument(t, issue.Key, "widget-work.md", ":::plan_task{#ready size=\"90\" steps=\"planner\"}\nPrepare the work\n:::\n")
	tour.WritePlan(t, issue, "6f3b51d2-8e0a-4a0e-9d61-2b2f5e0c7a41", map[string]any{
		"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1,
		"tasks": []map[string]any{{"id": "ready", "steps": []string{"planner"}}},
	})
	const reused = "\n:::plan_task{#ready size=\"30\"}\nA block that reuses the task's id\n:::\n"
	tour.IssueDocument(t, issue.Key, "widget-notes.md", "# Notes\n"+reused)
	apitest.SeedExec(t, tour.Database, "the spec holds a block with the task's id", `
		update artifact_versions v set markdown = v.markdown || $2
		from artifacts a where a.id = v.artifact_id and a.issue_key = $1 and a.is_primary`, issue.Key, reused)
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	timelineRun(t, tour, issue, "ready", "widget-planner", start, map[string]any{"role": "planner", "type": "planning"})

	answer := timelineAnswer(t, tour, issue.Key, "alice")
	task := timelineTaskByKey(t, answer, "ready")
	if len(answer.Tasks) != 1 || task.Estimate == nil || *task.Estimate != 90 || len(task.Runs) != 1 {
		t.Errorf("want one task ready with the plan's 90 minutes and its one run, and no task from the spec or the notes: %+v", answer.Tasks)
	}
}
