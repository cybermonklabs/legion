//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func timelineCompletionClock(t *testing.T, task timelineTestTask) *time.Time {
	t.Helper()
	var at *time.Time
	if err := json.Unmarshal(task.DoneAt, &at); err != nil {
		t.Fatalf("decode done_at %s: %v", task.DoneAt, err)
	}
	return at
}

func requireTimelineTaskCompletion(t *testing.T, task timelineTestTask, done bool, at *time.Time) {
	t.Helper()
	got := timelineCompletionClock(t, task)
	if task.Done == nil || *task.Done != done || (got == nil) != (at == nil) || got != nil && !got.Equal(*at) {
		t.Fatalf("task %s completion = %+v, want done %t and done_at %v", task.Key, task, done, at)
	}
}

func TestIssueTimelineUsesPrivateRunsForCompletion(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"private newest attempt failed", "private attempt still open", "private run after recorded merge"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			issue, private := tour.Issue(t), tour.Issue(t)
			project := tour.ProjectOf(t, private)
			testserver.MakeDependencyNoticeProjectPrivate(t, tour, project)
			tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
				"tasks": []map[string]any{{"id": "widget", "steps": []string{"implementer", "reviewer"}}}})
			start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
			at := func(m int) time.Time { return start.Add(time.Duration(m) * time.Minute) }
			step := func(role string, place, minute int, session, result string) string {
				t.Helper()
				id := timelineRun(t, tour, issue, "widget", session, at(minute), map[string]any{"role": role, "step": place})
				if result != "" {
					tour.WriteStep(t, issue, id, map[string]any{"result": result, "ended_at": at(minute + 1)})
				}
				return id
			}
			step("implementer", 1, 1, "public-builder", "passed")
			step("reviewer", 2, 3, "public-reviewer", "passed")
			if variant == "private run after recorded merge" {
				tour.WriteStep(t, issue, uuid.NewString(), map[string]any{
					"task": "widget", "step": 0, "kind": "merge", "role": "merger",
					"generation": 1, "result": "passed", "ended_at": at(5),
				})
			}
			before := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "bob"), "widget")
			if before.Done == nil || !*before.Done || timelineCompletionClock(t, before) == nil {
				t.Fatalf("control task should initially be done: %+v", before)
			}
			var id string
			switch variant {
			case "private newest attempt failed":
				id = step("reviewer", 2, 10, "private-reviewer", "failed")
			case "private attempt still open":
				id = step("reviewer", 2, 10, "private-reviewer", "")
			case "private run after recorded merge":
				id = step("implementer", 1, 10, "private-builder", "")
			}
			setTimelineEstimateWriterProject(t, tour, id, project)
			owner := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "widget")
			outsider := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "bob"), "widget")
			if len(owner.Runs) != len(before.Runs)+1 || len(outsider.Runs) != len(before.Runs) {
				t.Fatalf("private run visibility changed: owner has %d runs, outsider has %d, before %d", len(owner.Runs), len(outsider.Runs), len(before.Runs))
			}
			requireTimelineTaskCompletion(t, owner, false, nil)
			requireTimelineTaskCompletion(t, outsider, false, nil)
		})
	}
}

func TestIssueTimelineDatesOnlyVisiblePassingWork(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue, private := tour.Issue(t), tour.Issue(t)
	project := tour.ProjectOf(t, private)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, project)
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "work", "steps": []string{"implementer", "reviewer"}}}})
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	built, reviewed := start.Add(time.Minute), start.Add(3*time.Minute)
	builder := timelineRun(t, tour, issue, "work", "builder", start, nil)
	tour.WriteStep(t, issue, builder, map[string]any{"result": "passed", "ended_at": built})
	reviewer := timelineRun(t, tour, issue, "work", "reviewer", start.Add(2*time.Minute), map[string]any{"step": 2, "role": "reviewer"})
	tour.WriteStep(t, issue, reviewer, map[string]any{"result": "passed", "ended_at": reviewed})
	setTimelineEstimateWriterProject(t, tour, reviewer, project)
	requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work"), true, &reviewed)
	outsider := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "bob"), "work")
	if len(outsider.Runs) != 1 {
		t.Fatalf("the outsider must see only the public run: %+v", outsider.Runs)
	}
	requireTimelineTaskCompletion(t, outsider, true, &built)

	setTimelineEstimateWriterProject(t, tour, builder, project)
	outsider = timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "bob"), "work")
	if len(outsider.Runs) != 0 {
		t.Fatalf("the outsider must see no private runs: %+v", outsider.Runs)
	}
	requireTimelineTaskCompletion(t, outsider, true, nil)

	closed := start.Add(10 * time.Minute)
	closeTimelineEstimateIssue(t, tour, issue, closed)
	requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "bob"), "work"), true, &closed)
}

func TestIssueTimelineKeepsPrivateNativePass(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	private := rig.RouteTour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, rig.RouteTour, private)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-private-native-pass")
	binding := rig.Confirm(t, attempt, team, worker)
	apitest.WantStatus(t, "record a passing task report", rig.Submit(t, attempt, binding, worker, report.Facts{
		Summary: "Built the widget", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
	}), http.StatusOK)
	before := timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "bob"), "work")
	if len(before.Runs) != 1 || before.Done == nil || !*before.Done || timelineCompletionClock(t, before) == nil {
		t.Fatalf("control must show a visible passing task: %+v", before)
	}
	apitest.SeedExec(t, rig.Database, "record the passing run under a private team",
		`update workflow_task_attempts set team_project = $3 where issue_key = $1 and id = $2`, rig.Issue.Key, attempt, private)
	var closed *time.Time
	if err := rig.Database.Pool.QueryRow(t.Context(), `select closed_at from workflow_task_slots where issue_key = $1 and task_id = 'work'`, rig.Issue.Key).Scan(&closed); err != nil {
		t.Fatal(err)
	}
	owner := timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice"), "work")
	outsider := timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "bob"), "work")
	if len(owner.Runs) != 1 || len(outsider.Runs) != 0 {
		t.Fatalf("the recorded run must remain visible to its project member only: owner %+v, outsider %+v", owner.Runs, outsider.Runs)
	}
	requireTimelineTaskCompletion(t, owner, true, timelineCompletionClock(t, before))
	requireTimelineTaskCompletion(t, outsider, true, closed)
}

func TestIssueTimelineDoesNotUseHiddenMergeTimeToKeepTaskDone(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue, private := tour.Issue(t), tour.Issue(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, tour.ProjectOf(t, private))
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "work", "steps": []string{"implementer"}}}})
	const repo = "example/widgets"
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	passed, merged := start.Add(time.Minute), start.Add(30*time.Minute)
	run := timelineRun(t, tour, issue, "work", "builder", start, map[string]any{"repo": repo, "pull_request": 22})
	tour.WriteStep(t, issue, run, map[string]any{"result": "passed", "ended_at": passed})
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 22, State: "merged", MergedAt: &merged, Issue: private.Key})
	requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "bob"), "work"), true, &passed)
	merge := uuid.NewString()
	tour.WriteStep(t, issue, merge, map[string]any{"task": "work", "step": 0, "kind": "merge", "role": "merger",
		"generation": 1, "session": "merger", "started_at": start.Add(10 * time.Minute)})
	tour.WriteStep(t, issue, merge, map[string]any{"result": "failed", "ended_at": start.Add(11 * time.Minute)})
	for _, reader := range []string{"alice", "bob"} {
		requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, reader), "work"), false, nil)
	}
}

func TestIssueTimelineKeepsPlannedPassAcrossRetainedGenerations(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	work := map[string]any{"id": "work", "steps": []string{"implementer"}}
	writePlan := func(generation int, tasks ...map[string]any) {
		t.Helper()
		tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": generation, "tasks": tasks})
	}
	writePlan(1, work)
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	passed := start.Add(time.Minute)
	run := timelineRun(t, tour, issue, "work", "builder", start, nil)
	tour.WriteStep(t, issue, run, map[string]any{"result": "passed", "ended_at": passed})
	requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work"), true, &passed)
	writePlan(2, work, map[string]any{"id": "extra", "steps": []string{"implementer"}})
	requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work"), true, &passed)
	writePlan(3, map[string]any{"id": "work", "steps": []string{"implementer", "reviewer"}})
	requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work"), false, nil)
	writePlan(4, work)
	requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work"), false, nil)
}
