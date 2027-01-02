//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func requireAgentTask(t *testing.T, what string, response *httptest.ResponseRecorder, want testserver.TaskTextRig, task, text string) report.AgentTask {
	t.Helper()
	got := apitest.DecodeBody[report.AgentTask](t, apitest.WantStatus(t, what, response, http.StatusOK))
	if got.Issue != want.Issue.Key || got.Attempt != want.Attempt || got.Launch != 1 || got.BindingID != want.Binding ||
		got.TeamRun != want.Team || got.TaskKey != want.TaskKey(t, task) || got.Role == "" || got.Text != text || got.ReadAt.IsZero() {
		t.Fatalf("%s: got %+v, want the launch %s:1 of task %s on %s with its text", what, got, want.Attempt, task, want.Issue.Key)
	}
	return got
}

func TestAWorkerReadsItsTaskBySession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	requireTextRefusal(t, "a session that never had a launch", rig.AgentTask(t, rig.Bound.Token, rig.Bound), apicode.NoTaskReady)
	rig.Saved(t, "bind the worker without a text", rig.Bound.Token, nil)
	requireTextRefusal(t, "a launch that has no text yet", rig.AgentTask(t, rig.Bound.Token, rig.Bound), apicode.NoTaskReady)
	rig.Saved(t, "save the text", rig.Bound.Token, map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)})

	opened := rig.AgentTask(t, rig.Bound.Token, rig.Bound)
	first := requireAgentTask(t, "the first read", opened, rig, "work", taskTextWork)
	if first.Role != "implementer" {
		t.Fatalf("the answer has the role %q, want the one of the task in the plan, implementer", first.Role)
	}
	again := rig.AgentTask(t, rig.Bound.Token, rig.Bound)
	if again.Body.String() != opened.Body.String() {
		t.Fatalf("the second read answered %s, want the first answer's bytes %s", again.Body.String(), opened.Body.String())
	}
	if seen := rig.Eligibility(t); seen.TaskText == nil || seen.TaskText.ReadAt == nil || !seen.TaskText.ReadAt.Equal(first.ReadAt) {
		t.Fatalf("the daemon's check answered %+v, want the time of the worker's first read %s", seen.TaskText, first.ReadAt)
	}
}

func TestOnlyTheSessionItselfReadsItsTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	rig.Saved(t, "save the text before a session is bound", "", map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)})
	requireTextRefusal(t, "no session is bound yet", rig.AgentTask(t, rig.Bound.Token, rig.Bound), apicode.NoTaskReady)
	rig.Saved(t, "bind the worker", rig.Bound.Token, nil)
	for what, caller := range map[string]testserver.TourCaller{
		"another worker of the project": rig.Worker(t, "session-another-worker"),
		"the daemon":                    rig.Daemon,
		"a person":                      testserver.TourPerson("alice"),
	} {
		requireTextRefusal(t, what, rig.AgentTask(t, rig.Bound.Token, caller), apicode.RunReportForbidden)
	}
	if state := rig.Eligibility(t); state.TaskText.ReadAt != nil {
		t.Fatalf("a refused read was recorded at %s", state.TaskText.ReadAt)
	}
	other := rig.Worker(t, "session-without-a-launch")
	requireTextRefusal(t, "another worker asks for itself", rig.AgentTask(t, other.Token, other), apicode.NoTaskReady)
	requireTextRefusal(t, "another worker asks for a session that has no launch", rig.AgentTask(t, "session-that-never-was", other), apicode.RunReportForbidden)
	requireAgentTask(t, "the session itself", rig.AgentTask(t, rig.Bound.Token, rig.Bound), rig, "work", taskTextWork)
	apitest.WantStatus(t, "retire the launch", rig.Call(t, http.MethodDelete, "/runs/"+rig.Attempt+"/launches/1?cancel=true", rig.Daemon, nil), http.StatusOK)
	requireTextRefusal(t, "another worker asks after the launch was taken", rig.AgentTask(t, rig.Bound.Token, other), apicode.RunReportForbidden)
}

func TestALaunchThatWasTakenIsNamedAndAReportedOneIsNot(t *testing.T) {
	t.Parallel()
	release := func(t *testing.T, rig testserver.TaskTextRig) {
		apitest.WantStatus(t, "close the task", rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon,
			map[string]string{"team_run": rig.Team, "attempt": rig.Attempt}), http.StatusOK)
	}
	retire := func(t *testing.T, rig testserver.TaskTextRig) {
		apitest.WantStatus(t, "retire the launch", rig.Call(t, http.MethodDelete, "/runs/"+rig.Attempt+"/launches/1?cancel=true", rig.Daemon, nil), http.StatusOK)
	}
	reported := func(t *testing.T, rig testserver.TaskTextRig) {
		apitest.WantStatus(t, "report the work", rig.Submit(t, rig.Attempt, rig.Binding, rig.Bound,
			report.Facts{Summary: "Done", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	}
	const byThePlan = "it was stopped, changed, released or given to another agent"
	for name, end := range map[string]struct {
		how  func(*testing.T, testserver.TaskTextRig)
		want apicode.Code
		why  string
	}{
		"its issue was stopped": {func(t *testing.T, rig testserver.TaskTextRig) {
			apitest.SetIssueStatus(t, rig.Handler, rig.Issue.Key, "backlog")
			apitest.SetIssueStatus(t, rig.Handler, rig.Issue.Key, "todo")
		}, apicode.TaskLaunchTaken, byThePlan},
		"its task was released": {release, apicode.TaskLaunchTaken, byThePlan},
		"a plan edit took its task out": {func(t *testing.T, rig testserver.TaskTextRig) {
			rig.SetPlan(t, map[string]any{"id": "other", "role": "implementer"})
		}, apicode.TaskLaunchTaken, byThePlan},
		"retired":                       {retire, apicode.TaskLaunchTaken, "Legion ended this start of its agent"},
		"reported":                      {reported, apicode.NoTaskReady, ""},
		"reported and then retired too": {func(t *testing.T, rig testserver.TaskTextRig) { reported(t, rig); retire(t, rig) }, apicode.NoTaskReady, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskTextRig(t)
			rig.Saved(t, "save the text", rig.Bound.Token, map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)})
			end.how(t, rig)
			response := rig.AgentTask(t, rig.Bound.Token, rig.Bound)
			requireTextRefusal(t, "read after the end", response, end.want)
			named := apitest.DecodeBody[struct {
				Error   string `json:"error"`
				Attempt string `json:"attempt"`
				Launch  int64  `json:"launch"`
			}](t, response)
			if taken := end.want == apicode.TaskLaunchTaken; taken && (named.Attempt != rig.Attempt || named.Launch != 1) ||
				!taken && (named.Attempt != "" || named.Launch != 0) {
				t.Fatalf("the refusal %s names the launch %s:%d, and the launch is %s:1", end.want.Name(), named.Attempt, named.Launch, rig.Attempt)
			}
			if !strings.HasSuffix(named.Error, end.why) {
				t.Fatalf("the refusal says %q, want the reason %q", named.Error, end.why)
			}
			requireTextRefusal(t, "the same read for a launch that is named as reported", rig.AgentTask(t, rig.Bound.Token, rig.Bound, rig.Attempt+":1"), apicode.NoTaskReady)
			var read *time.Time
			if err := rig.Database.Pool.QueryRow(t.Context(), `select read_at from workflow_launch_task_texts where issue_key = $1`, rig.Issue.Key).Scan(&read); err != nil || read != nil {
				t.Fatalf("a refused read was recorded at %v (%v)", read, err)
			}
		})
	}
}

// openTask gives worker an open launch of a task of the plan, with its text.
func openTask(t *testing.T, rig testserver.TaskWorkflowRig, worker testserver.TourCaller, team, task string) testserver.TaskTextRig {
	t.Helper()
	one := testserver.TaskTextRig{TaskWorkflowRig: rig, Attempt: rig.Take(t, task, team), Team: team, Binding: uuid.NewString(), Bound: worker}
	one.Saved(t, "save the text of "+task, worker.Token, map[string]any{"text": "Do " + task + ".", "plan_id": one.PlanID(t)})
	return one
}

func TestTwoOpenTasksOfOneSessionComeInTheirOrder(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "zebra", "role": "implementer"}, map[string]any{"id": "ant", "role": "implementer"})
	team, worker := uuid.NewString(), rig.Worker(t, "session-of-two-tasks")
	first, second := openTask(t, rig, worker, team, "zebra"), openTask(t, rig, worker, team, "ant")
	read := func(reported ...string) *httptest.ResponseRecorder {
		return rig.AgentTask(t, worker.Token, worker, reported...)
	}

	requireAgentTask(t, "nothing is read: the one confirmed first", read(), first, "zebra", "Do zebra.")
	requireAgentTask(t, "a repeat after a lost answer", read(), first, "zebra", "Do zebra.")
	requireAgentTask(t, "a launch that is not this session's is named", read(uuid.NewString()+":1", first.Attempt+":2"), first, "zebra", "Do zebra.")
	requireAgentTask(t, "the report of the first is on its way", read(first.Attempt+":1"), second, "ant", "Do ant.")
	requireAgentTask(t, "a repeat of that request", read(first.Attempt+":1"), second, "ant", "Do ant.")
	requireAgentTask(t, "both are read: the earliest read", read(), first, "zebra", "Do zebra.")
	requireTextRefusal(t, "both reports are on their way", read(first.Attempt+":1", second.Attempt+":1"), apicode.NoTaskReady)
	for _, malformed := range []string{first.Attempt, first.Attempt + ":0", first.Attempt + ":x", "x:1", ""} {
		requireTextRefusal(t, "reported="+malformed, read(malformed), apicode.RunReportInput)
	}

	apitest.WantStatus(t, "retire the second launch", rig.Call(t, http.MethodDelete, "/runs/"+second.Attempt+"/launches/1?cancel=true", rig.Daemon, nil), http.StatusOK)
	requireAgentTask(t, "the newest launch was taken and an older one is open", read(), first, "zebra", "Do zebra.")
	apitest.WantStatus(t, "report the first", rig.Submit(t, first.Attempt, first.Binding, worker,
		report.Facts{Summary: "Done", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	taken := read()
	requireTextRefusal(t, "the newest launch was taken and no other is open", taken, apicode.TaskLaunchTaken)
	named := apitest.DecodeBody[struct {
		Error   string `json:"error"`
		Attempt string `json:"attempt"`
		Launch  int64  `json:"launch"`
	}](t, taken)
	if named.Attempt != second.Attempt || named.Launch != 1 || !strings.Contains(named.Error, "Legion ended this start of its agent") {
		t.Fatalf("the refusal = %+v, want the taken launch %s:1 and the reason for retirement", named, second.Attempt)
	}
}

func TestTheTaskThatAWorkerReadFirstComesAgainBeforeAnOlderOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "older", "role": "implementer"}, map[string]any{"id": "newer", "role": "implementer"})
	team, worker := uuid.NewString(), rig.Worker(t, "session-of-a-newer-task")
	older, newer := openTask(t, rig, worker, team, "older"), openTask(t, rig, worker, team, "newer")
	initial := rig.AgentTask(t, worker.Token, worker, older.Attempt+":1")
	requireAgentTask(t, "the older report is on its way", initial, newer, "newer", "Do newer.")
	requireAgentTask(t, "only the older launch has not yet been read", rig.AgentTask(t, worker.Token, worker, newer.Attempt+":1"), older, "older", "Do older.")
	replay := rig.AgentTask(t, worker.Token, worker)
	requireAgentTask(t, "both were read: first read wins over first confirmation", replay, newer, "newer", "Do newer.")
	if replay.Body.String() != initial.Body.String() {
		t.Fatalf("the first read returned %s, but reading the same launch again returned %s", initial.Body, replay.Body)
	}
}

// No call returns the report of a task today, so the row is changed by hand.
func TestAReturnedReportOpensItsTaskAgain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	rig.Saved(t, "save the text", rig.Bound.Token, map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)})
	apitest.WantStatus(t, "report the work", rig.Submit(t, rig.Attempt, rig.Binding, rig.Bound,
		report.Facts{Summary: "Done", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	requireTextRefusal(t, "reported", rig.AgentTask(t, rig.Bound.Token, rig.Bound), apicode.NoTaskReady)
	apitest.SeedExec(t, rig.Database, "return the report", `update workflow_run_reports set state = 'returned', reason = 'The commit is not on the branch.' where issue_key = $1`, rig.Issue.Key)
	requireAgentTask(t, "returned", rig.AgentTask(t, rig.Bound.Token, rig.Bound), rig, "work", taskTextWork)
}

func TestAWorkerReadsNoTaskOfAProjectThatItMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	rig.Saved(t, "save the text", rig.Bound.Token, map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)})
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	apitest.SeedExec(t, rig.Database, "close the project to the worker's person", `update projects set visibility = 'private', owner = 'carol' where key = $1`, project)
	requireTextRefusal(t, "the task of a project that is closed to the worker", rig.AgentTask(t, rig.Bound.Token, rig.Bound), apicode.NoTaskReady)
	apitest.SeedExec(t, rig.Database, "open the project again", `update projects set visibility = 'public' where key = $1`, project)
	requireAgentTask(t, "the same task in an open project", rig.AgentTask(t, rig.Bound.Token, rig.Bound), rig, "work", taskTextWork)
}

func TestAWorkerReadsATaskThatItsTeamTookFromAnotherProject(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	source.SetPlan(t, apitest.GraphTask("work"))
	taken := testserver.TakeOutsideTaskForRecovery(t, source, "work")
	rig := testserver.TaskTextRig{TaskWorkflowRig: source, Attempt: taken.Grant.Attempt, Team: taken.Grant.TeamRun, Binding: taken.Binding, Bound: taken.Worker}
	apitest.WantStatus(t, "the team's daemon saves the text", source.Call(t, http.MethodPut, "/runs/"+rig.Attempt+"/launches/1", taken.Taker.Daemon,
		map[string]any{"team_run": rig.Team, "session": rig.Bound.Token, "binding_id": rig.Binding, "readiness_revision": source.LaunchRevision(t, rig.Attempt),
			"task_text": map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)}}), http.StatusOK)
	requireAgentTask(t, "the worker of the other project's team", rig.AgentTask(t, rig.Bound.Token, rig.Bound), rig, "work", taskTextWork)
}

func TestATaskWhoseInputWasRejectedIsNotReadyForItsWorker(t *testing.T) {
	t.Parallel()
	after := newRejectedInputRig(t)
	apitest.WantStatus(t, "the worker still hears about its launch", after.Call(t, http.MethodGet, "/runs/"+after.Attempt+"/launches/1?task=after", after.Bound, nil), http.StatusOK)
	requireTextRefusal(t, "a launch that is not ready", after.AgentTask(t, after.Bound.Token, after.Bound), apicode.NoTaskReady)
	other := testserver.TaskWorkflowRig{RouteTour: after.RouteTour, Issue: after.RouteTour.Issue(t)}
	other.Daemon = testserver.OutageByItsDaemon(t, other.RouteTour, core.LegionProjectOfForTest(other.Issue.Key), nil).As
	other.SetPlan(t, map[string]any{"id": "ready", "role": "reviewer"})
	ready := openTask(t, other, after.Bound, uuid.NewString(), "ready")
	requireAgentTask(t, "a later launch that is ready", after.AgentTask(t, after.Bound.Token, after.Bound), ready, "ready", "Do ready.")
}

func TestAStepWithoutATaskPlanIsNoTaskOfItsWorker(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	worker, run := rig.Worker(t, "session-of-a-step"), uuid.NewString()
	apitest.WantStatus(t, "start a step", rig.Call(t, http.MethodPut, "/steps/"+run, rig.Daemon,
		apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key)))), http.StatusOK)
	apitest.WantStatus(t, "bind its worker", rig.Call(t, http.MethodPut, "/runs/"+run+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
		report.Binding{Session: worker.Token, Start: 1, BindingID: uuid.NewString()}), http.StatusOK)
	requireTextRefusal(t, "a session whose only launch is a step", rig.AgentTask(t, worker.Token, worker), apicode.NoTaskReady)
}
