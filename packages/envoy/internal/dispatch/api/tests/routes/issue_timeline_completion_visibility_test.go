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

func TestIssueTimelineCompletionDateIgnoresPrivatePassTime(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name, result string
		recorded     bool
		wantMinute   int
	}{
		{"recorded pass", "passed", true, 12},
		{"planned pass", "passed", false, 12},
		{"visible work after the passing end", "failed", true, 8},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			project := tour.Project(t)
			testserver.MakeDependencyNoticeProjectPrivate(t, tour, project)
			start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
			at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
			want := at(fixture.wantMinute)
			for _, privateMinute := range []int{10, 13} {
				issue := tour.Issue(t)
				steps := []string{"implementer", "reviewer"}
				built := at(11)
				if fixture.recorded {
					steps = steps[:1]
					built = at(1)
				}
				tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "work", "steps": steps}}})
				builder := timelineRun(t, tour, issue, "work", "builder", at(0), nil)
				tour.WriteStep(t, issue, builder, map[string]any{"result": "passed", "ended_at": built})
				public := timelineRun(t, tour, issue, "work", "public-reviewer", at(8), map[string]any{"step": 3, "role": "reviewer"})
				tour.WriteStep(t, issue, public, map[string]any{"result": fixture.result, "ended_at": at(12)})
				private := uuid.NewString()
				privateFields := map[string]any{
					"task": "work", "generation": 1, "step": 2, "kind": "step", "role": "reviewer",
					"session": "private-worker", "started_at": at(9), "result": "passed", "ended_at": at(privateMinute),
				}
				if fixture.recorded {
					privateFields["step"], privateFields["kind"], privateFields["role"] = 0, "merge", "merger"
				}
				tour.WriteStep(t, issue, private, privateFields)
				setTimelineEstimateWriterProject(t, tour, private, project)
				tour.WriteStep(t, issue, uuid.NewString(), apitest.WithFields(apitest.TourRetroStart(), map[string]any{
					"task": "work", "started_at": at(20), "result": "passed", "ended_at": at(21),
				}))

				owner := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work")
				outsider := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "bob"), "work")
				if len(owner.Runs) != 4 || len(outsider.Runs) != 3 {
					t.Fatalf("want four runs for the owner and three for the outsider, got %d and %d", len(owner.Runs), len(outsider.Runs))
				}
				requireTimelineTaskCompletion(t, outsider, true, &want)
			}
		})
	}
}

func TestIssueTimelineCompletionDateIgnoresHiddenRunOrder(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	private := tour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
	issueWithPlan := func(t *testing.T) apitest.TourIssue {
		t.Helper()
		issue := tour.Issue(t)
		tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "work", "steps": []string{"implementer"}}}})
		return issue
	}
	mergeRun := func(t *testing.T, issue apitest.TourIssue, begun, ended int) string {
		t.Helper()
		id := uuid.NewString()
		tour.WriteStep(t, issue, id, map[string]any{
			"task": "work", "generation": 1, "step": 0, "kind": "merge", "role": "merger",
			"session": "merger", "started_at": at(begun), "result": "passed", "ended_at": at(ended),
		})
		return id
	}
	outsiderTask := func(t *testing.T, issue apitest.TourIssue, runs int) timelineTestTask {
		t.Helper()
		owner := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work")
		outsider := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "bob"), "work")
		if len(owner.Runs) != runs+1 || len(outsider.Runs) != runs {
			t.Fatalf("want %d visible runs and one private run, got %d for the outsider and %d for the owner", runs, len(outsider.Runs), len(owner.Runs))
		}
		return outsider
	}
	t.Run("visible pull request with a private recorded pass", func(t *testing.T) {
		const repo, number = "example/widgets", 22
		merged := at(20)
		apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: number, State: "merged", MergedAt: &merged})
		for _, minute := range []int{4, 11} {
			issue := issueWithPlan(t)
			builder := timelineRun(t, tour, issue, "work", "builder", at(6), map[string]any{"repo": repo, "pull_request": number})
			tour.WriteStep(t, issue, builder, map[string]any{"result": "passed", "ended_at": at(10)})
			hidden := mergeRun(t, issue, minute, minute+1)
			setTimelineEstimateWriterProject(t, tour, hidden, private)

			outsider := outsiderTask(t, issue, 1)
			if len(outsider.Outputs) != 1 || outsider.Outputs[0].Kind != "pull_request" {
				t.Fatalf("the outsider must see the merged pull request, got %+v", outsider.Outputs)
			}
			requireTimelineTaskCompletion(t, outsider, true, &merged)
		}
	})
	t.Run("visible recorded pass with a private rerun", func(t *testing.T) {
		passed := at(10)
		for _, minute := range []int{7, 11} {
			issue := issueWithPlan(t)
			mergeRun(t, issue, 6, 10)
			reviewer := timelineRun(t, tour, issue, "work", "reviewer", at(8), map[string]any{"step": 2, "role": "reviewer"})
			tour.WriteStep(t, issue, reviewer, map[string]any{"result": "passed", "ended_at": at(12)})
			hidden := timelineRun(t, tour, issue, "work", "private-builder", at(minute), nil)
			tour.WriteStep(t, issue, hidden, map[string]any{"result": "passed", "ended_at": at(minute + 2)})
			setTimelineEstimateWriterProject(t, tour, hidden, private)

			requireTimelineTaskCompletion(t, outsiderTask(t, issue, 2), true, &passed)
		}
	})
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

func TestIssueTimelineHidesTheEndOfAPrivateRecordOfAVisiblePass(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	private := rig.RouteTour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, rig.RouteTour, private)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-visible-native-pass")
	binding := rig.Confirm(t, attempt, team, worker)
	apitest.WantStatus(t, "record a passing task report", rig.Submit(t, attempt, binding, worker, report.Facts{
		Summary: "Built the widget", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
	}), http.StatusOK)
	visible := timelineCompletionClock(t, timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "bob"), "work"))
	recorded := apitest.DatabaseClock(t, rig.Database)
	started := recorded.Add(-time.Hour)
	if visible == nil || !recorded.After(*visible) {
		t.Fatalf("the private record must end after the visible run, at %v, got %v", visible, recorded)
	}
	apitest.WantStatus(t, "record the run as a step", rig.Call(t, http.MethodPut, "/steps/"+attempt, rig.Daemon, map[string]any{
		"task": "work", "step": 1, "kind": "step", "role": "implementer", "generation": 1,
		"started_at": started, "ended_at": recorded, "result": "passed", "session": "private-recorder",
	}), http.StatusOK)
	apitest.SeedExec(t, rig.Database, "the record is of a daemon of a private project",
		`update workflow_nodes set made_by = jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || $2::text) where kind = 'step' and id = $1`, attempt, private)
	owner := timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice"), "work")
	outsider := timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "bob"), "work")
	if len(owner.Runs) != 1 || len(outsider.Runs) != 1 || owner.Runs[0].Session != "private-recorder" || outsider.Runs[0].Session != "session-visible-native-pass" {
		t.Fatalf("each reader must see the run in the form they may see: owner %+v, outsider %+v", owner.Runs, outsider.Runs)
	}
	t.Logf("the outsider's run ends %s, done_at is %s; the private record ends %s", outsider.Runs[0].EndedAt, outsider.DoneAt, recorded)
	requireTimelineTaskCompletion(t, owner, true, &recorded)
	requireTimelineTaskCompletion(t, outsider, true, visible)
}

func TestIssueTimelineKeepsATaskOpenForThePullRequestThatOnlyTheAttemptOfAnImportedRunNames(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue, private := tour.Issue(t), tour.ProjectOf(t, tour.Issue(t))
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "widget", "steps": []string{"implementer", "reviewer"}}}})
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
	imported := timelineRun(t, tour, issue, "widget", "first-builder", at(1), map[string]any{"role": "implementer", "step": 1})
	tour.WriteStep(t, issue, imported, map[string]any{"result": "failed", "ended_at": at(2)})
	for i, role := range []string{"implementer", "reviewer"} {
		run := timelineRun(t, tour, issue, "widget", "later-worker", at(3+2*i), map[string]any{"role": role, "step": i + 1})
		tour.WriteStep(t, issue, run, map[string]any{"result": "passed", "ended_at": at(4 + 2*i)})
	}
	const repo, pull = "example/widgets", 31
	apitest.SeedTaskRun(t, tour.Database, apitest.TaskRun{ID: imported, Issue: issue.Key, TaskKey: "default/widget", Role: "implementer", Type: "implementation",
		Team: private, Started: at(1), Starts: []apitest.TaskRunStart{{Session: "first-builder", Agent: "widget-builder",
			Place: report.Placement{Workspace: "issue", PlaceKey: "widgets", Repository: repo, PullRequest: pull}}}})
	merged := at(8)
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: pull, State: "merged", MergedAt: &merged})
	passed := at(6)
	requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "widget"), true, &merged)
	requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "bob"), "widget"), true, &passed)
	apitest.SeedExec(t, tour.Database, "open the pull request again",
		`update pull_request_heads set state = 'open', merged_at = null where repo = $1 and number = $2`, repo, pull)
	for _, reader := range []string{"alice", "bob"} {
		requireTimelineTaskCompletion(t, timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, reader), "widget"), false, nil)
	}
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
