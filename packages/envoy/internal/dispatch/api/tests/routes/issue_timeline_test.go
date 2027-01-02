//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type timelineTestOutput struct {
	Kind   string    `json:"kind"`
	Name   string    `json:"name"`
	Ref    string    `json:"ref"`
	At     time.Time `json:"at"`
	Number int       `json:"number"`
}

type timelineTestRun struct {
	Role          string          `json:"role"`
	Attempt       int             `json:"attempt"`
	EndedAt       json.RawMessage `json:"ended_at"`
	Result        json.RawMessage `json:"result"`
	Session       string          `json:"session_id"`
	Agent         string          `json:"agent"`
	Retrospective *bool           `json:"retrospective"`
}

type timelineTestTask struct {
	Key            string               `json:"key"`
	IssueKey       string               `json:"issue_key"`
	IssueStatus    string               `json:"issue_status"`
	IssueClosedAt  *time.Time           `json:"issue_closed_at"`
	TaskStateKnown *bool                `json:"task_state_known"`
	Label          string               `json:"label"`
	Estimate       *int                 `json:"estimate_minutes"`
	Done           *bool                `json:"done"`
	Needs          []string             `json:"needs"`
	InPlan         bool                 `json:"in_plan"`
	DoneAt         json.RawMessage      `json:"done_at"`
	Runs           []timelineTestRun    `json:"runs"`
	Outputs        []timelineTestOutput `json:"outputs"`
}

type timelineTestAnswer struct {
	Key             string               `json:"issue_key"`
	AsOf            time.Time            `json:"as_of"`
	DueDate         json.RawMessage      `json:"due_date"`
	ClosedAt        json.RawMessage      `json:"closed_at"`
	Tasks           []timelineTestTask   `json:"tasks"`
	OmittedTasks    int                  `json:"omitted_tasks"`
	Outputs         []timelineTestOutput `json:"outputs"`
	SignsIncomplete bool                 `json:"signs_incomplete"`
}

const timelinePlan = `:::plan_task{#ready steps="planner"}
Prepare the work
:::

:::plan_task{#work steps="implementer" size="120" needs="dispatch://%s/artifact/plan-md#b-ready"}
Build the widget
:::
`

func timelineRequest(t *testing.T, issue, reader string) *http.Request {
	t.Helper()
	return apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+issue+"?exclude=artifacts&include=timeline", nil, reader)
}

func timelineOf[T any](t testing.TB, response *httptest.ResponseRecorder) T {
	t.Helper()
	read := apitest.DecodeBody[struct {
		Timeline *T `json:"timeline"`
	}](t, response)
	if read.Timeline == nil {
		t.Fatalf("the issue read answered no timeline: %s", response.Body)
	}
	return *read.Timeline
}

func timelineAnswer(t *testing.T, tour *testserver.RouteTour, issue, reader string) timelineTestAnswer {
	t.Helper()
	return timelineOf[timelineTestAnswer](t, apitest.WantStatus(t, "read the issue timeline", tour.Serve(timelineRequest(t, issue, reader)), http.StatusOK))
}

func timelineRun(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, task, session string, at time.Time, fields map[string]any) string {
	t.Helper()
	id := uuid.NewString()
	start := apitest.WithFields(apitest.TourTaskStart(task, 1), map[string]any{
		"session": session, "agent": "widget-builder", "started_at": at,
	})
	tour.WriteStep(t, issue, id, apitest.WithFields(start, fields))
	return id
}

func TestIssueTimelineEmptyPlan(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", "# Plan\n")
	for _, key := range []string{issue.Key, tour.Issue(t).Key} {
		answer := timelineAnswer(t, tour, key, "alice")
		if answer.Key != key || answer.AsOf.IsZero() || string(answer.DueDate) != "null" || answer.Tasks == nil || len(answer.Tasks) != 0 || answer.Outputs == nil {
			t.Fatalf("timeline = %+v, want issue key, as_of, null due_date, tasks [] and issue outputs", answer)
		}
	}
}

func TestIssueTimelineDatesTheLatestIssueClose(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	timelineRun(t, tour, issue, "work", "open-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), nil)

	change := func(status string) *time.Time {
		t.Helper()
		reply := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": status}, "alice")
		written := apitest.DecodeBody[struct {
			ClosedAt *time.Time `json:"closed_at"`
		}](t, apitest.WantStatus(t, "change issue status to "+status, reply, http.StatusOK))
		return written.ClosedAt
	}
	check := func(stage string, want *time.Time) {
		t.Helper()
		answer := timelineAnswer(t, tour, issue.Key, "alice")
		var closed *time.Time
		err := json.Unmarshal(answer.ClosedAt, &closed)
		if err != nil || (closed == nil) != (want == nil) || closed != nil && want != nil && !closed.Equal(*want) {
			t.Errorf("%s: timeline closed_at = %s, want %v (decode: %v)", stage, answer.ClosedAt, want, err)
		}
		if len(answer.Tasks) != 2 || answer.Tasks[1].Key != "work" || string(answer.Tasks[1].DoneAt) != "null" {
			t.Errorf("%s: issue closure must leave the open task without a pass, got %+v", stage, answer.Tasks)
		}
	}

	check("before closing", nil)
	first := change("done")
	check("first close", first)
	change("todo")
	check("after reopening", nil)
	second := change("done")
	if first == nil || second == nil || !second.After(*first) {
		t.Fatalf("fixture must record two distinct close times, got %v then %v", first, second)
	}
	check("second close", second)
}

func TestIssueTimelineAttemptsAndOpenRun(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	base := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	for i, result := range []string{"failed", "stopped", ""} {
		at := base.Add(time.Duration(i) * 10 * time.Minute)
		id := timelineRun(t, tour, issue, "work", fmt.Sprintf("worker-%d", i), at, nil)
		if result != "" {
			tour.WriteStep(t, issue, id, map[string]any{"ended_at": at.Add(time.Minute), "result": result})
		}
	}

	server := httptest.NewServer(tour.Handler)
	defer server.Close()
	request := timelineRequest(t, issue.Key, "alice")
	request.URL.Scheme, request.URL.Host, request.RequestURI = "http", strings.TrimPrefix(server.URL, "http://"), ""
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET over HTTP = %d %s, %v; want 200", response.StatusCode, body, err)
	}
	t.Logf("GET %s = %s", request.URL.Path, body)
	var read struct {
		Timeline timelineTestAnswer `json:"timeline"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatal(err)
	}
	answer := read.Timeline
	if len(answer.Tasks) != 2 || answer.Tasks[0].Key != "ready" || answer.Tasks[0].Estimate != nil {
		t.Fatalf("want ready then work in plan order, ready without an estimate; got %+v", answer.Tasks)
	}
	task := answer.Tasks[1]
	if !task.InPlan || task.Key != "work" || task.Label != "Build the widget" || task.Estimate == nil || *task.Estimate != 120 || !slices.Equal(task.Needs, []string{"ready"}) {
		t.Fatalf("work task has the wrong plan facts: %+v", task)
	}
	if len(task.Runs) != 3 {
		t.Fatalf("work runs = %+v, want three", task.Runs)
	}
	for i, want := range []string{`"failed"`, `"stopped"`, "null"} {
		run := task.Runs[i]
		if run.Role != "implement" || run.Attempt != i+1 || string(run.Result) != want || (string(run.EndedAt) == "null") != (i == 2) || run.Session != fmt.Sprintf("worker-%d", i) || run.Agent != "widget-builder" {
			t.Errorf("run %d = %+v, want attempt %d with result %s", i, run, i+1, want)
		}
	}
}

func TestIssueTimelineSortsRunsAcrossPlanGenerations(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	base := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	timelineRun(t, tour, issue, "work", "later-start", base.Add(time.Minute), map[string]any{"generation": 1})
	timelineRun(t, tour, issue, "work", "earlier-start", base, map[string]any{"generation": 2})

	answer := timelineAnswer(t, tour, issue.Key, "alice")
	if len(answer.Tasks) != 2 || answer.Tasks[1].Key != "work" {
		t.Fatalf("want the work task in plan order, got %+v", answer.Tasks)
	}
	runs := answer.Tasks[1].Runs
	if len(runs) != 2 || runs[0].Session != "earlier-start" || runs[1].Session != "later-start" {
		t.Fatalf("runs = %+v, want earlier start before later start across generations", runs)
	}
}

func TestIssueTimelineKeepsRunsOfRemovedTasks(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	selected := tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "removed", "steps": []string{"implementer"}}, {"id": "never-ran", "steps": []string{"implementer"}}}})
	timelineRun(t, tour, issue, "removed", "old-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), nil)
	document := tour.IssueDocument(t, issue.Key, "plan.md", `:::plan_task{#removed}
Retired task
:::

:::plan_task{#never-ran}
Retired before it ran
:::
`)
	before := timelineAnswer(t, tour, issue.Key, "alice")
	if len(before.Tasks) != 2 || before.Tasks[0].Key != "removed" || !before.Tasks[0].InPlan ||
		before.Tasks[1].Key != "never-ran" || !before.Tasks[1].InPlan {
		t.Fatalf("the previous document must list both tasks: %+v", before.Tasks)
	}
	if latest := testserver.UploadIssueDocument(t, tour.Handler, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key)); latest.ID != document.ID {
		t.Fatalf("replacing the plan made document %s, want a new version of %s", latest.ID, document.ID)
	}
	plan, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, issue.Key)
	if err != nil || plan == nil || plan.ID != selected.ID || len(plan.Tasks) != 2 ||
		plan.Tasks[0].ID != "removed" || plan.Tasks[1].ID != "never-ran" {
		t.Fatalf("Legion must still select both tasks after the document removes them, got %+v, %v", plan, err)
	}
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	if len(answer.Tasks) != 3 || answer.Tasks[0].Key != "ready" || answer.Tasks[1].Key != "work" {
		t.Fatalf("tasks = %+v, want ready, work, removed in that order", answer.Tasks)
	}
	task := answer.Tasks[2]
	if task.Key != "removed" || task.InPlan || task.Label != "removed" || task.Estimate != nil || task.Needs == nil || len(task.Needs) != 0 || len(task.Runs) != 1 {
		t.Fatalf("removed task must retain its one run: %+v", task)
	}
}

func TestIssueTimelinePlacesPullRequests(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	const repo = "example/widgets"
	apitest.WritePullRequestHeads(t, tour.Database,
		apitest.PullRequestHead{Repo: repo, Number: 7, State: "open"},
		apitest.PullRequestHead{Repo: repo, Number: 8, State: "open", Issue: issue.Key})
	timelineRun(t, tour, issue, "work", "pull-worker", apitest.DatabaseClock(t, tour.Database), map[string]any{"repo": repo, "pull_request": 7})
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	if len(answer.Tasks) != 2 || len(answer.Tasks[1].Outputs) != 1 || answer.Tasks[1].Outputs[0].Kind != "pull_request" || answer.Tasks[1].Outputs[0].Number != 7 {
		t.Fatalf("task outputs = %+v, want pull request 7 only on work", answer.Tasks)
	}
	var pulls []int
	for _, output := range answer.Outputs {
		if output.Kind == "pull_request" {
			pulls = append(pulls, output.Number)
		}
	}
	if !slices.Equal(pulls, []int{8}) {
		t.Fatalf("issue outputs = %+v, want pull request 8 only at issue level", answer.Outputs)
	}
}

func TestIssueTimelineConcealsHiddenPullRequest(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue, hidden := tour.Issue(t), tour.Issue(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, tour.ProjectOf(t, hidden))
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	const repo = "example/concealed-widget"
	const pullURL = "https://github.com/example/concealed-widget/pull/889"
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 889, State: "open", Issue: hidden.Key, Url: pullURL})
	timelineRun(t, tour, issue, "work", "pull-worker", apitest.DatabaseClock(t, tour.Database), map[string]any{"repo": repo, "pull_request": 889})
	visible := apitest.WantStatus(t, "read as project owner", tour.Serve(timelineRequest(t, issue.Key, "alice")), http.StatusOK)
	refused := apitest.WantStatus(t, "read as a person outside the private project", tour.Serve(timelineRequest(t, issue.Key, "bob")), http.StatusOK)
	if !strings.Contains(visible.Body.String(), pullURL) {
		t.Fatalf("owner response did not contain the fixture pull request: %s", visible.Body)
	}
	for _, secret := range []string{repo, hidden.Key, `"number":889`} {
		if strings.Contains(refused.Body.String(), secret) {
			t.Errorf("hidden pull request left %q in %s", secret, refused.Body)
		}
	}
	visibleFields, refusedFields := timelineOf[map[string]any](t, visible), timelineOf[map[string]any](t, refused)
	delete(visibleFields, "as_of")
	delete(refusedFields, "as_of")
	visibleFields["tasks"].([]any)[1].(map[string]any)["outputs"] = []any{}
	if !reflect.DeepEqual(visibleFields, refusedFields) {
		t.Fatalf("hiding the pull request leaked a distinct response shape or removed the run: %s", refused.Body)
	}
}

func TestIssueTimelineMergedPullRequestDoesNotFinishTask(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	at := apitest.DatabaseClock(t, tour.Database)
	const repo = "example/widgets"
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 12, State: "merged", Issue: issue.Key, MergedAt: &at})
	timelineRun(t, tour, issue, "work", "pull-worker", at.Add(-time.Minute), map[string]any{"repo": repo, "pull_request": 12})
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	if len(answer.Tasks) != 2 || len(answer.Tasks[1].Outputs) != 1 || answer.Tasks[1].Outputs[0].Number != 12 || string(answer.Tasks[1].DoneAt) != "null" ||
		answer.Tasks[1].Done == nil || *answer.Tasks[1].Done {
		t.Fatalf("merged pull request must be shown without finishing its task: %+v", answer.Tasks)
	}
}

func TestIssueTimelineDatesRecordedTaskPass(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-widget-implementer")
	binding := rig.Confirm(t, attempt, team, worker)
	apitest.WantStatus(t, "record the native task report", rig.Submit(t, attempt, binding, worker, report.Facts{
		Summary: "Built the widget", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
	}), http.StatusOK)
	answer := timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice")
	if len(answer.Tasks) != 1 || len(answer.Tasks[0].Runs) != 1 {
		t.Fatalf("want the selected task and its native run, got %+v", answer.Tasks)
	}
	work := answer.Tasks[0]
	if work.Key != "work" || !work.InPlan || string(work.Runs[0].Result) != `"passed"` ||
		string(work.DoneAt) == "null" || !slices.Equal(work.DoneAt, work.Runs[0].EndedAt) {
		t.Fatalf("want the task dated by its recorded pass, got done_at=%s, run=%+v", work.DoneAt, work.Runs[0])
	}

	ended := apitest.DatabaseClock(t, rig.Database).Add(-time.Hour)
	for _, fields := range []map[string]any{
		{"task": "work", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "session": "session-widget-implementer", "started_at": ended.Add(-time.Hour)},
		{"ended_at": ended, "result": "passed"},
	} {
		apitest.WantStatus(t, "write the step record of the run", rig.Call(t, http.MethodPut, "/steps/"+attempt, rig.Daemon, fields), http.StatusOK)
	}
	requireStepEnd := func() {
		t.Helper()
		work := timelineTaskByKey(t, timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice"), "work")
		if at := timelineCompletionClock(t, work); len(work.Runs) != 1 || !slices.Equal(work.DoneAt, work.Runs[0].EndedAt) || at == nil || !at.Equal(ended) {
			t.Fatalf("the task is done at %s, want %s, the end that the step record gives its one run: %+v", work.DoneAt, ended, work.Runs)
		}
	}
	requireStepEnd()
	apitest.SeedExec(t, rig.Database, "leave the start of the attempt without an end", `update workflow_run_launches set ended_at = null where run_id = $1::uuid`, attempt)
	apitest.SeedExec(t, rig.Database, "leave the report without the time of its acceptance", `update events set payload = payload - 'receipt' where type = $1`, report.Event)
	requireStepEnd()
}

func TestIssueTimelineAttributesDocumentVersionsWithinTheRun(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	id := timelineRun(t, tour, issue, "work", "document-writer", start, nil)
	tour.WriteStep(t, issue, id, map[string]any{"ended_at": start.Add(2 * time.Minute), "result": "passed"})
	insideAt, outsideAt := start.Add(time.Minute), start.Add(3*time.Minute)
	for _, doc := range []struct {
		name    string
		at      time.Time
		session string
	}{
		{"inside.md", insideAt, "document-writer"},
		{"outside.md", outsideAt, "document-writer"},
		{"other-writer.md", insideAt, "other-session"},
	} {
		artifact := tour.IssueDocument(t, issue.Key, doc.name, "# Notes\n")
		apitest.SeedExec(t, tour.Database, "attribute a document version", `update artifact_versions set
			created_at = $2, authors = jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $3::text)) where artifact_id = $1`,
			artifact.ID, doc.at, doc.session)
	}
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	if len(answer.Tasks) != 2 || len(answer.Tasks[1].Outputs) != 1 {
		t.Fatalf("want exactly one task document output, got %+v", answer.Tasks)
	}
	inside := answer.Tasks[1].Outputs[0]
	if inside.Kind != "document" || inside.Name != "inside.md" || !inside.At.Equal(insideAt) || !strings.HasPrefix(inside.Ref, "dispatch://"+issue.Key+"/artifact/") {
		t.Errorf("task document output = %+v", inside)
	}
	for name, at := range map[string]time.Time{"outside.md": outsideAt, "other-writer.md": insideAt} {
		if !slices.ContainsFunc(answer.Outputs, func(out timelineTestOutput) bool {
			return out.Kind == "document" && out.Name == name && out.At.Equal(at)
		}) {
			t.Errorf("issue outputs = %+v, want %s at issue level", answer.Outputs, name)
		}
	}
	if slices.ContainsFunc(answer.Outputs, func(out timelineTestOutput) bool { return out.Name == "inside.md" }) {
		t.Errorf("issue outputs = %+v, want inside.md only on task", answer.Outputs)
	}
}

func TestIssueTimelineConcealsUnreadableIssue(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, tour.ProjectOf(t, issue))
	apitest.WantStatus(t, "owner can see the timeline", tour.Serve(timelineRequest(t, issue.Key, "alice")), http.StatusOK)
	refusal := tour.Serve(timelineRequest(t, issue.Key, "bob"))
	other := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/step-tasks", nil, "bob")
	code, _ := testserver.RefusalOf(t, refusal)
	otherCode, _ := testserver.RefusalOf(t, other)
	if refusal.Code != http.StatusNotFound || refusal.Code != other.Code || code != "ISSUE_NOT_FOUND" || code != otherCode {
		t.Fatalf("timeline = %d %s, step-tasks = %d %s; want both 404 ISSUE_NOT_FOUND", refusal.Code, refusal.Body, other.Code, other.Body)
	}
}

// TestIssueTimelineQueryCountDoesNotGrow gives the timeline's optional reads a budget of its own, so
// that a slow first read does not leave them out of one of the two counts.
func TestIssueTimelineQueryCountDoesNotGrow(t *testing.T) {
	t.Parallel()
	trace := &apitest.PoolStatements{}
	tour := testserver.NewRouteTourTracing(t, trace)
	tour.Served.Hooks.TimelineOptionalBudget.Store(int64(time.Minute))
	marked := context.WithValue(t.Context(), apitest.CountedRead{}, true)
	var one int
	if err := tour.Database.Pool.QueryRow(marked, "select 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("run tracing control: %d, %v", one, err)
	}
	if !slices.ContainsFunc(trace.Since(0), func(stmt apitest.DrivenStatement) bool { return stmt.Marked && stmt.Sql == "select 1" }) {
		t.Fatal("tracer did not see a marked database statement")
	}
	measure := func(count int) int {
		t.Helper()
		issue := tour.Issue(t)
		start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
		var plan strings.Builder
		for i := 1; i <= count; i++ {
			fmt.Fprintf(&plan, ":::plan_task{#work-%d steps=\"implementer\"}\nBuild part %d\n:::\n\n", i, i)
		}
		tour.IssueDocument(t, issue.Key, "plan.md", plan.String())
		for i := 1; i <= count; i++ {
			repo := fmt.Sprintf("example/widget-%d-%d", count, i)
			task, session := fmt.Sprintf("work-%d", i), fmt.Sprintf("worker-%d", i)
			apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: i, State: "open", Issue: issue.Key})
			timelineRun(t, tour, issue, task, session, start, map[string]any{"repo": repo, "pull_request": i})
			artifact := tour.IssueDocument(t, issue.Key, task+".md", "# Notes\n")
			apitest.SeedExec(t, tour.Database, "attribute fixture document to its run", `update artifact_versions set
				created_at = $2, authors = jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $3::text)) where artifact_id = $1`,
				artifact.ID, start.Add(time.Minute), session)
		}
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, tour.ProjectOf(t, issue))
		request := timelineRequest(t, issue.Key, "alice")
		before := trace.Count()
		answer := timelineOf[timelineTestAnswer](t, apitest.WantStatus(t, "read the measured timeline", tour.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))), http.StatusOK))
		statements := slices.DeleteFunc(trace.Since(before), func(stmt apitest.DrivenStatement) bool { return !stmt.Marked })
		if answer.SignsIncomplete {
			t.Fatalf("%d tasks: the read ran out of the budget of its optional reads, so it counts none of them: %d SQL statements", count, len(statements))
		}
		if !slices.ContainsFunc(statements, func(stmt apitest.DrivenStatement) bool {
			return strings.Contains(stmt.Sql, "from wanted join pull_request_heads")
		}) {
			t.Fatal("the measured request skipped the pull request visibility query")
		}
		if len(answer.Tasks) != count {
			t.Fatalf("wanted %d tasks, got %d", count, len(answer.Tasks))
		}
		for i, task := range answer.Tasks {
			key, session := fmt.Sprintf("work-%d", i+1), fmt.Sprintf("worker-%d", i+1)
			if task.Key != key || len(task.Runs) != 1 || task.Runs[0].Session != session || len(task.Outputs) != 2 ||
				task.Outputs[0].Kind != "pull_request" || task.Outputs[0].Number != i+1 ||
				task.Outputs[1].Kind != "document" || task.Outputs[1].Name != key+".md" {
				t.Fatalf("wanted one run, pull request, and document for %s, got %+v", key, task)
			}
		}
		t.Logf("%d tasks, runs, task pull requests in distinct repositories, and task documents: %d SQL statements", count, len(statements))
		return len(statements)
	}
	if small, large := measure(1), measure(24); !reflect.DeepEqual(small, large) {
		t.Fatalf("query count rose from %d to %d", small, large)
	}
}
