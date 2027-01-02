//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func timelineTaskByKey(t *testing.T, answer timelineTestAnswer, key string) timelineTestTask {
	t.Helper()
	i := slices.IndexFunc(answer.Tasks, func(task timelineTestTask) bool { return task.Key == key })
	if i < 0 {
		t.Fatalf("timeline does not show task %q: %+v", key, answer.Tasks)
	}
	return answer.Tasks[i]
}

func TestIssueTimelineDatesPassRetainedByNewPlan(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	work := map[string]any{"id": "work", "role": "implementer"}
	rig.SetPlan(t, work)
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-timeline-retained-pass")
	binding := rig.Confirm(t, attempt, team, worker)
	apitest.WantStatus(t, "record the original task's pass", rig.Submit(t, attempt, binding, worker, report.Facts{
		Summary: "Built the widget", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
	}), http.StatusOK)
	before := timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice"), "work")
	if len(before.Runs) != 1 || string(before.Runs[0].Result) != `"passed"` || string(before.Runs[0].EndedAt) == "null" {
		t.Fatalf("the original plan must have a dated passing run: %+v", before)
	}
	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select a new generation keeping the same task",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{work, {"id": "extra", "role": "implementer"}},
		}), http.StatusOK))
	if selected.Generation != 2 || len(selected.Tasks) != 2 {
		t.Fatalf("the replacement plan should contain two tasks in generation 2: %+v", selected)
	}
	workflow := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read Legion's retained pass",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if kept := apitest.TaskAttemptIn(t, workflow, attempt); !kept.PassStands {
		t.Fatalf("the original pass must still stand after the plan changed: %+v", kept)
	}
	after := timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice"), "work")
	if !after.InPlan || !slices.Equal(after.DoneAt, before.Runs[0].EndedAt) {
		t.Fatalf("the task retained by the new plan has done_at %s, want the original run's end %s", after.DoneAt, before.Runs[0].EndedAt)
	}
}

func TestIssueTimelineDoesNotDateAnInvalidatedPass(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"), apitest.ReviewOfJoin("owed-review"))
	attempt := fixture.Take(t, "join", fixture.Team)
	joiner := fixture.Worker(t, "session-timeline-joiner")
	binding := fixture.ConfirmAt(t, attempt, joiner, apitest.TaskWorkflowHead)
	pass := fixture.ReportFor(t, attempt, binding, joiner, report.Facts{
		Summary: "Joined the widget work", Verdict: "pass", Commit: apitest.TaskWorkflowHead,
	})
	review := fixture.Take(t, "review", fixture.Team)
	reviewer := fixture.Worker(t, "session-timeline-reviewer")
	reviewBinding := fixture.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	owed := fixture.Take(t, "owed-review", fixture.Team)
	fixture.ConfirmAt(t, owed, fixture.Worker(t, "session-timeline-owed-reviewer"), apitest.TaskWorkflowHead)
	testserver.CloseReportedTask(t, fixture, "join", attempt)
	if original := apitest.TaskAttemptIn(t, fixture.Workflow(t), attempt); !original.PassStands {
		t.Fatalf("the stopped task's pass should stand before the review fails: %+v", original)
	}
	fixture.ReportReview(t, review, reviewBinding, reviewer, "fail")
	if invalidated := apitest.TaskAttemptIn(t, fixture.Workflow(t), attempt); invalidated.PassStands || invalidated.Report == nil || invalidated.Report.ID != pass.ID {
		t.Fatalf("the failed review must invalidate the pass without dropping its report: %+v", invalidated)
	}
	work := timelineTaskByKey(t, timelineAnswer(t, fixture.RouteTour, fixture.Issue.Key, "alice"), "join")
	if len(work.Runs) != 1 || work.Runs[0].Session != joiner.Token || string(work.Runs[0].Result) != `"passed"` || string(work.DoneAt) != "null" {
		t.Fatalf("the task must retain its historical passing run and have null done_at: %+v", work)
	}
}

func TestIssueTimelineDatesRecordedPositionalCompletion(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "work", "steps": []string{"implementer", "reviewer"}}}})
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	ended := start.Add(2 * time.Minute)
	id := timelineRun(t, tour, issue, "work", "positional-builder", start, nil)
	tour.WriteStep(t, issue, id, map[string]any{"result": "passed", "ended_at": start.Add(time.Minute)})
	read := func() timelineTestTask {
		t.Helper()
		return timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work")
	}
	if task := read(); len(task.Runs) != 1 || string(task.DoneAt) != "null" {
		t.Fatalf("a passing implementation step alone does not finish an old task: %+v", task)
	}
	tour.WriteStep(t, issue, uuid.NewString(), map[string]any{
		"task": "work", "step": 0, "kind": "merge", "role": "merger",
		"generation": 1, "result": "passed", "ended_at": ended,
	})
	finished := read()
	var doneAt *time.Time
	if err := json.Unmarshal(finished.DoneAt, &doneAt); err != nil || doneAt == nil || !doneAt.Equal(ended) {
		t.Errorf("the positional task's done_at is %s, want its recorded merge end %s (decode error %v)", finished.DoneAt, ended, err)
	}
	apitest.SeedExec(t, tour.Database, "the start that the implementation step's session took up", `insert into workflow_run_launches
		(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id) values ($1, $2::uuid, 1, 'work', 'step', 1, 1, 'positional-builder', gen_random_uuid())`, issue.Key, id)
	apitest.SeedTaskRun(t, tour.Database, apitest.TaskRun{Issue: issue.Key, TaskKey: workflowstore.PlanningTaskKey, Role: "planner", Started: ended,
		Starts: []apitest.TaskRunStart{{Session: "next-planner"}}})
	if task := read(); string(task.DoneAt) != string(finished.DoneAt) {
		t.Errorf("a planning attempt must preserve the recorded completion of a task that step records alone hold: %+v", task)
	}
	retro := uuid.NewString()
	tour.WriteStep(t, issue, retro, apitest.WithFields(apitest.TourRetroStart(), map[string]any{
		"task": "work", "started_at": ended.Add(time.Second),
	}))
	if task := read(); string(task.DoneAt) != string(finished.DoneAt) {
		t.Errorf("a retrospective after the merge must preserve the recorded completion: %+v", task)
	}
	tour.WriteStep(t, issue, retro, map[string]any{"result": "passed", "ended_at": ended.Add(2 * time.Second)})
	timelineRun(t, tour, issue, "work", "positional-replacement", ended.Add(time.Minute), nil)
	task := read()
	if len(task.Runs) != 4 || string(task.DoneAt) != "null" {
		t.Fatalf("a step that begins after the merge puts the task back at work: %+v", task)
	}
	var marked int
	for _, run := range task.Runs {
		if run.Retrospective != nil {
			var at time.Time
			if err := json.Unmarshal(run.EndedAt, &at); err != nil || !*run.Retrospective || !at.Equal(ended.Add(2*time.Second)) {
				t.Errorf("the retrospective flag must mark only the retrospective run: %+v", run)
			}
			marked++
		}
	}
	if marked != 1 {
		t.Errorf("want one retrospective among the four returned runs, got %d", marked)
	}
}

func TestIssueTimelineFinishesPositionalStepsWithoutTaskReports(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "widget", "steps": []string{"implementer:open", "reviewer+reviewer"}}}})
	const repo = "example/widgets"
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	at := func(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }
	merged := at(15)
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 21, State: "merged", MergedAt: &merged})
	run := func(role string, place, minute int, result string) string {
		t.Helper()
		id := timelineRun(t, tour, issue, "widget", "", at(minute), map[string]any{
			"role": role, "step": place, "repo": repo, "pull_request": 21,
		})
		if result != "" {
			tour.WriteStep(t, issue, id, map[string]any{"result": result, "ended_at": at(minute + 1)})
		}
		return id
	}
	done := func(stage string, want *time.Time) timelineTestTask {
		t.Helper()
		task := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "widget")
		var got *time.Time
		if err := json.Unmarshal(task.DoneAt, &got); err != nil || (got == nil) != (want == nil) ||
			got != nil && want != nil && !got.Equal(*want) {
			t.Errorf("%s: done_at = %s, want %v (decode %v)", stage, task.DoneAt, want, err)
		}
		return task
	}

	done("merge alone", nil)
	run("implementer", 1, 1, "passed")
	run("reviewer", 2, 3, "passed")
	done("the second reviewer has not run", nil)
	run("reviewer", 3, 5, "passed")
	run("reviewer", 3, 7, "failed")
	done("the newest attempt failed", nil)
	run("reviewer", 3, 9, "passed")
	workflow := apitest.DecodeBody[report.TaskWorkflow](t, apitest.WantStatus(t, "read the positional workflow",
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, "alice"), http.StatusOK))
	if len(workflow.Attempts) != 5 || len(workflow.Tasks) != 0 {
		t.Fatalf("fixture must project five positional attempts without native slots: %+v", workflow)
	}
	for _, attempt := range workflow.Attempts {
		if attempt.TaskKey != "" || attempt.Report != nil || len(attempt.Launches) != 0 || attempt.PassStands || attempt.Step == nil {
			t.Fatalf("fixture did not exercise the positional projection: %+v", attempt)
		}
	}
	done("all three planned positions passed", &merged)
	retry := run("reviewer", 3, 17, "")
	task := done("an open retry reopens the task", nil)
	last := task.Runs[len(task.Runs)-1]
	if last.Session != "" || last.Agent != "widget-builder" || string(last.EndedAt) != "null" {
		t.Errorf("open positional run should expose its agent without a session: %+v", last)
	}
	tour.WriteStep(t, issue, retry, map[string]any{"result": "passed", "ended_at": at(18)})
	passedAgain := at(18)
	done("the final passing end is later than the merge", &passedAgain)
}

func TestIssueTimelineCompletionUsesHiddenPullStateWithoutItsClock(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue, private := tour.Issue(t), tour.Issue(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, tour.ProjectOf(t, private))
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "widget", "steps": []string{"implementer", "reviewer"}}}})
	const repo = "example/widgets"
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	passed, publicMerge, hiddenMerge := start.Add(5*time.Minute), start.Add(10*time.Minute), start.Add(20*time.Minute)
	for i, role := range []string{"implementer", "reviewer"} {
		run := timelineRun(t, tour, issue, "widget", "widget-worker", start.Add(time.Duration(i)*time.Minute), map[string]any{
			"role": role, "step": i + 1, "repo": repo, "pull_request": 21 + i,
		})
		tour.WriteStep(t, issue, run, map[string]any{"result": "passed", "ended_at": passed})
	}
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 21, State: "merged", MergedAt: &publicMerge})
	check := func(stage, reader string, want *time.Time, outputs int) {
		t.Helper()
		task := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, reader), "widget")
		var got *time.Time
		if err := json.Unmarshal(task.DoneAt, &got); err != nil || (got == nil) != (want == nil) ||
			got != nil && want != nil && !got.Equal(*want) || len(task.Outputs) != outputs {
			t.Errorf("%s as %s: done_at = %s, outputs = %+v, want date %v and %d outputs (decode %v)", stage, reader, task.DoneAt, task.Outputs, want, outputs, err)
		}
		if reader == "bob" && slices.ContainsFunc(task.Outputs, func(output timelineTestOutput) bool { return output.Number == 22 }) {
			t.Errorf("hidden pull appeared in the outside reader's task: %+v", task.Outputs)
		}
	}
	check("missing pull", "alice", nil, 1)
	check("missing pull", "bob", nil, 1)
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 22, State: "open", Issue: private.Key})
	check("hidden open pull", "alice", nil, 2)
	check("hidden open pull", "bob", nil, 1)
	apitest.SeedExec(t, tour.Database, "merge the hidden pull",
		`update pull_request_heads set state = 'merged', merged_at = $2 where repo = $1 and number = 22`, repo, hiddenMerge)
	check("hidden merged pull", "alice", &hiddenMerge, 2)
	check("hidden merged pull", "bob", &publicMerge, 1)
	apitest.SeedExec(t, tour.Database, "make the hidden pull the only merge",
		`update pull_request_heads set state = 'closed', merged_at = null where repo = $1 and number = 21`, repo)
	check("hidden pull is the only merge", "alice", &hiddenMerge, 2)
	check("hidden pull is the only merge", "bob", &passed, 1)
	apitest.SeedExec(t, tour.Database, "close the other pull without merging",
		`update pull_request_heads set state = 'closed', merged_at = null where repo = $1 and number = 22`, repo)
	check("every pull closed without a merge", "alice", nil, 2)
	check("every pull closed without a merge", "bob", nil, 1)
}

func TestIssueTimelineUsesPullTiedByAnUnreadableRun(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue, private := tour.Issue(t), tour.Issue(t)
	privateProject := tour.ProjectOf(t, private)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, privateProject)
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "widget", "steps": []string{"implementer"}}}})
	const repo = "example/widgets"
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	old := timelineRun(t, tour, issue, "widget", "private-worker", start,
		map[string]any{"repo": repo, "pull_request": 41})
	tour.WriteStep(t, issue, old, map[string]any{"result": "failed", "ended_at": start.Add(time.Minute)})
	apitest.SeedExec(t, tour.Database, "the first run was written by a private project", `
		update workflow_nodes set made_by = jsonb_build_object('kind', 'session', 'id', 'private-worker', 'project', $2::text)
		where kind = 'step' and id = $1`, old, privateProject)
	next := timelineRun(t, tour, issue, "widget", "public-worker", start.Add(2*time.Minute), nil)
	passed, merged := start.Add(3*time.Minute), start.Add(4*time.Minute)
	tour.WriteStep(t, issue, next, map[string]any{"result": "passed", "ended_at": passed})
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 41, State: "open"})

	check := func(reader string, wantAt *time.Time, runs, outputs int) {
		t.Helper()
		answer := timelineAnswer(t, tour, issue.Key, reader)
		task := timelineTaskByKey(t, answer, "widget")
		var at *time.Time
		if err := json.Unmarshal(task.DoneAt, &at); err != nil || (at == nil) != (wantAt == nil) ||
			at != nil && wantAt != nil && !at.Equal(*wantAt) || len(task.Runs) != runs || len(task.Outputs) != outputs ||
			slices.ContainsFunc(answer.Outputs, func(output timelineTestOutput) bool { return output.Number == 41 }) {
			t.Errorf("%s: task %+v, issue outputs %+v, want date %v, %d runs and %d pull outputs", reader, task, answer.Outputs, wantAt, runs, outputs)
		}
	}
	check("alice", nil, 2, 1)
	check("bob", nil, 1, 0)
	apitest.SeedExec(t, tour.Database, "merge the pull tied by the private run",
		`update pull_request_heads set state = 'merged', merged_at = $2 where repo = $1 and number = 41`, repo, merged)
	check("alice", &merged, 2, 1)
	check("bob", &passed, 1, 0)
}

func TestIssueTimelineReadsWhenWorkflowAsksFail(t *testing.T) {
	t.Parallel()
	fault := &apitest.FailingStatement{Marker: "a.options, a.multiple, a.row_answer, a.row_resolution"}
	tour := testserver.NewRouteTourTracing(t, fault)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	at := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	timelineRun(t, tour, issue, "work", "", at, nil)

	apitest.WantStatus(t, "control: the workflow depends on its asks query", apitest.DispatchRequest(
		t, tour.Handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, "alice"), http.StatusInternalServerError)
	if got := fault.Failed.Load(); got != 1 {
		t.Fatalf("workflow asks failures = %d, want 1", got)
	}
	task := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work")
	if got := fault.Failed.Load(); got != 1 || !task.InPlan || len(task.Runs) != 1 || task.Runs[0].Agent != "widget-builder" {
		t.Fatalf("timeline must return plan and run facts without touching the failed query: task %+v, %d workflow asks failures", task, got)
	}
}

func TestIssueTimelineTreatsOvertakenPlanTasksAsHistory(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	plan := tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(`:::plan_task{#unused size="60"}
Unused work
:::

:::plan_task{#retired size="120"}
Retired work
:::

:::plan_task{#active size="30" needs="dispatch://%s/artifact/plan-md#b-retired"}
Active work
:::
`, issue.Key))
	for _, task := range []string{"unused", "retired"} {
		node := issue.Key + "/" + plan.Slug + "#" + task
		tag, err := tour.Database.Pool.Exec(t.Context(), `update graph_nodes set state = 'overtaken' where kind = 'block' and id = $1`, node)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("mark plan task %s overtaken: %v (%d rows)", node, err, tag.RowsAffected())
		}
	}
	timelineRun(t, tour, issue, "retired", "retired-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), nil)

	answer := timelineAnswer(t, tour, issue.Key, "alice")
	if len(answer.Tasks) != 2 || answer.Tasks[0].Key != "active" || answer.Tasks[1].Key != "retired" {
		t.Fatalf("want active then retired work with its run, and no unused row: %+v", answer.Tasks)
	}
	active, retired := answer.Tasks[0], answer.Tasks[1]
	if !active.InPlan || len(active.Needs) != 0 || retired.InPlan || retired.Estimate != nil || retired.Label != "Retired work" ||
		len(retired.Needs) != 0 || len(retired.Runs) != 1 {
		t.Errorf("overtaken work should retain its label and run, without an estimate or dependencies: %+v", answer.Tasks)
	}
}

func TestIssueTimelineClassifiesPositionalRunsByType(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	want := []struct{ role, roleType, phase string }{
		{"builder", "implementation", "implement"},
		{"quality-gate", "testing", "test"},
		{"security-reviewer", "review", "review"},
	}
	for i, run := range want {
		timelineRun(t, tour, issue, "work", run.role, start.Add(time.Duration(i)*time.Minute), map[string]any{
			"step": i + 1, "role": run.role, "type": run.roleType,
		})
	}
	work := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "work")
	if len(work.Runs) != len(want) {
		t.Fatalf("timeline showed %d positional runs, want all %d classified by type: %+v", len(work.Runs), len(want), work.Runs)
	}
	for i, run := range work.Runs {
		if run.Role != want[i].phase || run.Session != want[i].role {
			t.Errorf("positional run %d = %+v, want phase %s for session %s", i, run, want[i].phase, want[i].role)
		}
	}
}

func TestIssueTimelineClassifiesNativeRunByType(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "builder", "type": "implementation"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-timeline-builder")
	rig.Confirm(t, attempt, team, worker)
	work := timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice"), "work")
	if len(work.Runs) != 1 || work.Runs[0].Role != "implement" || work.Runs[0].Session != worker.Token {
		t.Fatalf("the native implementation must appear as one implement run for %s: %+v", worker.Token, work.Runs)
	}
}

func TestIssueTimelineReadsRenamedPlanDocument(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	plan := tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	renamed := apitest.CorrectedTitle(t, tour.Handler, plan.ID, "The widget plan")
	if renamed.Name != "The widget plan" || renamed.Slug != plan.Slug {
		t.Fatalf("renaming the plan must preserve the document slug: %+v", renamed)
	}
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	work := timelineTaskByKey(t, answer, "work")
	if len(answer.Tasks) != 2 || !work.InPlan || work.Label != "Build the widget" || !slices.Equal(work.Needs, []string{"ready"}) {
		t.Fatalf("the renamed plan must still show work and its dependency: %+v", answer.Tasks)
	}
}

func TestIssueTimelineReadsNewestVersionOfSelectedPlanDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, rig.Handler, rig.ProjectOf(t, rig.Issue), "example/widgets")
	rig.IssueDocument(t, rig.Issue.Key, "plan.md", "# No workflow tasks here\n")
	owner := "/api/v1/issues/" + rig.Issue.Key + "/artifacts"
	const name = "workflow.md"
	doc := rig.IssueDocument(t, rig.Issue.Key, name, ":::plan_task{#work}\nThe originally selected label\n:::\n")
	apitest.WantStatus(t, "select a plan document other than the plan role holder", rig.Call(t,
		http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "owner", "artifact_id": doc.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{apitest.GraphTask("work")},
		}), http.StatusOK)
	apitest.WantStatus(t, "write a newer version of the selected plan document", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		owner, map[string]any{"name": name, "content": ":::plan_task{#work size=\"45\"}\nThe newest label\n:::\n",
			"precondition": apitest.UploadBaseNamed(t, rig.Handler, owner, name)}, "alice"), http.StatusCreated)
	selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil || selected == nil || selected.Document == nil || selected.Document.ArtifactID != doc.ID || selected.Document.Version != 1 {
		t.Fatalf("the selected plan must still name version 1 of the workflow document, got %+v, %v", selected, err)
	}

	answer := timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice")
	work := timelineTaskByKey(t, answer, "work")
	if len(answer.Tasks) != 1 || !work.InPlan || work.Label != "The newest label" || work.Estimate == nil || *work.Estimate != 45 {
		t.Fatalf("want the tasks of the latest workflow document, got %+v", answer.Tasks)
	}
}

func TestIssueTimelineUsesSelectedPlanOverLaterHistoricalVersion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, rig.Handler, rig.ProjectOf(t, rig.Issue), "example/widgets")
	writePlan := func(task string) string {
		t.Helper()
		id := uuid.NewString()
		doc := rig.IssueDocument(t, rig.Issue.Key, task+".md", fmt.Sprintf(":::plan_task{#%s}\nTask %s\n:::\n", task, task))
		apitest.WantStatus(t, "record "+task+" plan", rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, map[string]any{
			"source": "owner", "artifact_id": doc.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{apitest.GraphTask(task)},
		}), http.StatusOK)
		return id
	}
	selectedID, historicalID := writePlan("selected-work"), writePlan("historical-work")
	apitest.SeedExec(t, rig.Database, "retain a later edit to the older plan node", `
		update workflow_nodes set made_at = (
			select made_at from workflow_nodes where kind = 'plan' and id = $2
		) - interval '1 minute' where kind = 'plan' and id = $1`, historicalID, selectedID)
	selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil || selected == nil || selected.ID != selectedID {
		t.Fatalf("Legion should still select plan %s, got %+v, %v", selectedID, selected, err)
	}
	history, err := workflowstore.IssuesPlans(t.Context(), rig.Database.Pool, []string{rig.Issue.Key})
	versions := history[rig.Issue.Key].Versions
	if err != nil || len(versions) < 2 || versions[len(versions)-1].Plan.ID != historicalID {
		t.Fatalf("history should end with a version of plan %s, got %+v, %v", historicalID, versions, err)
	}

	answer := timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice")
	if len(answer.Tasks) != 1 || answer.Tasks[0].Key != "selected-work" {
		t.Fatalf("want the task from Legion's selected plan, got %+v", answer.Tasks)
	}
}

func TestIssueTimelineReadsPlanRoleWithoutLegion(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", ":::plan_task{#write size=\"30\"}\nWrite the notes\n:::\n")
	if selected, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, issue.Key); err != nil || selected != nil {
		t.Fatalf("fixture must have no selected Legion plan, got %+v, %v", selected, err)
	}

	answer := timelineAnswer(t, tour, issue.Key, "alice")
	task := timelineTaskByKey(t, answer, "write")
	if len(answer.Tasks) != 1 || !task.InPlan || task.Label != "Write the notes" || task.Estimate == nil || *task.Estimate != 30 {
		t.Fatalf("want the task from the live plan role holder, got %+v", answer.Tasks)
	}
}

func TestIssueTimelineReadsStoredPlanEstimates(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	plan := tour.IssueDocument(t, issue.Key, "plan.md", "# Plan\n")
	const retained = `:::plan_task{#work size="90m"}
Build the widget
:::

:::plan_task{#unestimated size="0m"}
Decide how long the next step needs
:::
`
	apitest.SeedExec(t, tour.Database, "retain the plan's previous minute spelling",
		`update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, plan.ID, retained)
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	work := timelineTaskByKey(t, answer, "work")
	if work.Estimate == nil || *work.Estimate != 90 {
		t.Errorf("the retained estimate 90m should give 90 minutes: %+v", work)
	}
	if unestimated := timelineTaskByKey(t, answer, "unestimated"); unestimated.Estimate != nil {
		t.Errorf("a retained zero-minute estimate should leave estimate_minutes null: %+v", unestimated)
	}
}
