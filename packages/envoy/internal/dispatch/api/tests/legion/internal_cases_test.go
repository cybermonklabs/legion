//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type actForm struct {
	method, path, binding string
	body                  map[string]any
}

type issueAct struct{ old, internal actForm }

type caseCallers struct {
	issueCallers
	otherDaemon, worker, stranger testserver.TourCaller
	hidden                        string
}

func newCaseCallers(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, daemon testserver.TourCaller) caseCallers {
	t.Helper()
	hidden := tour.Issue(t).Key
	testserver.MakeProjectPrivateFor(t, tour.Database, *api.ServerDepsForTest(tour.Served), core.LegionProjectOfForTest(hidden), "alice")
	return caseCallers{
		issueCallers: newIssueCallers(tour, daemon), hidden: hidden,
		otherDaemon: testserver.OutageByItsDaemon(t, tour, tour.Project(t), nil).As,
		worker:      testserver.PeopleSession(t, tour, issue, "session-without-the-right"),
		stranger:    testserver.TourPerson("mallory"),
	}
}

type issueActs struct {
	testserver.TaskSettlementFixture
	callers caseCallers
}

func newIssueActs(t *testing.T, tasks ...map[string]any) issueActs {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t, tasks...)
	return issueActs{f, newCaseCallers(t, f.RouteTour, f.Issue, f.Daemon)}
}

func (f issueActs) request(t *testing.T, address, issue string, form actForm, caller testserver.TourCaller, key string) *http.Request {
	t.Helper()
	sent := testserver.TourRequest{As: caller}
	if form.body != nil {
		sent.Body = form.body
	}
	request := f.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{
		RouteRow: core.RouteRowForTest{Method: form.method, Pattern: address + "/issues/" + issue + form.path},
	}), sent, key)
	if form.binding != "" {
		request.Header.Set("X-Dispatch-Task-Binding", form.binding)
	}
	return request
}

func (f issueActs) at(t *testing.T, act issueAct, internal bool, caller testserver.TourCaller, key string) *httptest.ResponseRecorder {
	t.Helper()
	if internal {
		return f.Serve(f.request(t, core.InternalPrefix, f.Issue.Key, act.internal, caller, key))
	}
	return f.Serve(f.request(t, "/api/v2", f.Issue.Key, act.old, caller, key))
}

func (f issueActs) requireSameRefusals(t *testing.T, act issueAct, also ...string) {
	t.Helper()
	old, internal := "/api/v2"+act.old.path, core.InternalPrefix+act.internal.path
	on := func(issue string, caller testserver.TourCaller) func(string) *http.Request {
		return func(path string) *http.Request {
			if path == internal {
				return f.request(t, core.InternalPrefix, issue, act.internal, caller, "")
			}
			return f.request(t, "/api/v2", issue, act.old, caller, "")
		}
	}
	seen := map[string]bool{}
	for name, at := range map[string]func(string) *http.Request{
		"another project's daemon":                       on(f.Issue.Key, f.callers.otherDaemon),
		"a session that is no daemon":                    on(f.Issue.Key, f.callers.worker),
		"the deployment's shared token":                  on(f.Issue.Key, testserver.TourBearer("agent-token")),
		"a caller with no credential":                    on(f.Issue.Key, testserver.TourCaller{}),
		"the daemon, of a hidden issue":                  on(f.callers.hidden, f.Daemon),
		"a person who does not see the issue":            on(f.callers.hidden, f.callers.stranger),
		"a person, of an issue that does not exist":      on(missingIssueBeside(f.Issue.Key), f.callers.person),
		"the daemon, of an issue that does not exist":    on(missingIssueBeside(f.Issue.Key), f.Daemon),
		"a person who reads, of an issue they would see": on(f.Issue.Key, testserver.TourPerson("bob")),
	} {
		first, second := f.Serve(at(old)), f.Serve(at(internal))
		if first.Code != second.Code || first.Body.String() != second.Body.String() {
			t.Errorf("%s: %s answered %d %s, and %s answered %d %s", name, act.internal.path, second.Code, second.Body.String(), act.old.path, first.Code, first.Body.String())
		}
		seen[fmt.Sprint(first.Code)] = true
	}
	for _, status := range append([]string{"401", "403"}, also...) {
		if !seen[status] {
			t.Errorf("no caller of %s was answered %s, so the comparison does not show that refusal", act.old.path, status)
		}
	}
}

func (f issueActs) requireSameWrite(t *testing.T, what string, first, second issueAct, caller testserver.TourCaller, without ...string) {
	t.Helper()
	var wrote [2]string
	for index, act := range []issueAct{first, second} {
		wrote[index] = f.writeTwice(t, what, act, index == 1, caller)
		for _, value := range without {
			wrote[index] = strings.ReplaceAll(wrote[index], value, "")
		}
	}
	if len(without) > 0 && wrote[0] != wrote[1] {
		t.Errorf("%s answered %s at the old address and %s at the internal one", what, wrote[0], wrote[1])
	}
}

func (f issueActs) writeTwice(t *testing.T, what string, act issueAct, internalFirst bool, caller testserver.TourCaller) string {
	t.Helper()
	name := what + " at " + map[bool]string{false: act.old.path, true: act.internal.path}[internalFirst]
	written := withoutRecipients(t, apitest.WantStatus(t, name, f.at(t, act, internalFirst, caller, ""), http.StatusOK))
	repeat := apitest.WantStatus(t, "the repeat of "+name+" at the other address", f.at(t, act, !internalFirst, caller, ""), http.StatusOK)
	if again := withoutRecipients(t, repeat); again != written {
		t.Errorf("the repeat of %s at the other address answered %s, want the first answer %s", name, again, written)
	}
	return written
}

func (f issueActs) requireRefused(t *testing.T, what string, form actForm, code apicode.Code) {
	t.Helper()
	answer := f.Serve(f.request(t, core.InternalPrefix, f.Issue.Key, form, f.Daemon, ""))
	if got, _ := testserver.RefusalOf(t, answer); got != code.Name() {
		t.Errorf("%s answered %d %s, want the refusal %s", what, answer.Code, answer.Body.String(), code.Name())
	}
}

func releaseAct(task, state string, body map[string]any) issueAct {
	step := map[string]string{"closed": "close", "open": "open"}[state]
	return issueAct{
		old:      actForm{method: http.MethodPost, path: "/tasks/" + task + "/release/" + step, body: body},
		internal: actForm{method: http.MethodPost, path: "/tasks/" + task + "/release", body: apitest.WithFields(body, map[string]any{"state": state})},
	}
}

func TestATaskIsReleasedTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newIssueActs(t, map[string]any{"id": "build", "role": "implementer"}, map[string]any{"id": "check", "role": "implementer"}, map[string]any{"id": "free", "role": "implementer"})
	closing := func(task string) (issueAct, string) {
		release := uuid.NewString()
		return releaseAct(task, "closed", map[string]any{"team_run": f.Team, "attempt": f.Take(t, task, f.Team), "release_id": release}), release
	}
	first, build := closing("build")
	second, check := closing("check")
	f.requireSameRefusals(t, first, "404")
	f.requireSameWrite(t, "the close", first, second, f.Daemon)

	opening := func(task, release string) issueAct {
		return releaseAct(task, "open", map[string]any{"team_run": f.Team, "release_id": release, "ended": []any{}})
	}
	f.requireSameRefusals(t, opening("build", build), "404")
	for index, act := range []issueAct{opening("build", build), opening("check", check)} {
		key, internalFirst := uuid.NewString(), index == 1
		opened := apitest.WantStatus(t, "open the task", f.at(t, act, internalFirst, f.Daemon, key), http.StatusOK)
		for _, internal := range []bool{!internalFirst, internalFirst} {
			repeat := f.at(t, act, internal, f.Daemon, key)
			if repeat.Code != opened.Code || !apitest.Replayed(repeat) || repeat.Body.String() != opened.Body.String() {
				t.Errorf("the keyed repeat of the open (internal: %t) answered %d %s (replayed: %t), want the first answer %s",
					internal, repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), opened.Body.String())
			}
		}
	}
	for _, task := range []string{"build", "check"} {
		f.Take(t, task, f.Team)
	}

	untaken := releaseAct(url.PathEscape("default/free"), "closed", map[string]any{})
	apitest.WantStatus(t, "a person closes a task that nobody took", f.at(t, untaken, true, f.callers.person, ""), http.StatusOK)

	path := "/tasks/build/release"
	f.requireRefused(t, "a release with no state", actForm{method: http.MethodPost, path: path, body: map[string]any{"team_run": f.Team}}, apicode.StateInvalid)
	f.requireRefused(t, "a close that names ended launches", actForm{method: http.MethodPost, path: path,
		body: map[string]any{"state": "closed", "team_run": f.Team, "ended": []any{}}}, apicode.InvalidBody)
}

type boundLaunch struct {
	attempt, binding string
	worker           testserver.TourCaller
}

func (f issueActs) launch(t *testing.T, task string) boundLaunch {
	t.Helper()
	attempt, worker := f.Take(t, task, f.Team), f.Worker(t, "session-of-"+task)
	return boundLaunch{attempt: attempt, binding: f.Confirm(t, attempt, f.Team, worker), worker: worker}
}

func (f issueActs) report(t *testing.T, task string) (boundLaunch, string) {
	t.Helper()
	launch := f.launch(t, task)
	return launch, f.ReportFor(t, launch.attempt, launch.binding, launch.worker, report.Facts{Summary: "The work is done.", Commit: apitest.TaskWorkflowHead, Body: "{}"}).ID
}

func (f issueActs) stepReport(t *testing.T, worker string) (run, receipt string) {
	t.Helper()
	run = uuid.NewString()
	f.WriteStep(t, f.Issue, run, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(f.Issue.Key))))
	binding := report.Binding{Session: worker, Start: 1, BindingID: uuid.NewString()}
	apitest.WantStatus(t, "bind the run of "+worker, f.Call(t, http.MethodPut, "/runs/"+run+"/launches/1"+apitest.DurableReportBind, f.Daemon, binding), http.StatusOK)
	return run, f.ReportFor(t, run, binding.BindingID, f.Worker(t, worker), report.Facts{Summary: "The work is done.", Commit: apitest.TaskWorkflowHead, Body: "{}"}).ID
}

func settleAct(run, receipt, state string, body map[string]any) issueAct {
	route := map[string]string{"applied": "report-applications", "returned": "report-returns"}[state]
	return issueAct{
		old:      actForm{method: http.MethodPut, path: "/runs/" + run + "/" + route + "/" + receipt, body: body},
		internal: actForm{method: http.MethodPost, path: "/runs/" + run + "/reports/" + receipt + "/settle", body: apitest.WithFields(body, map[string]any{"state": state})},
	}
}

func independentTasks(names ...string) []map[string]any {
	tasks := make([]map[string]any, 0, len(names))
	for _, name := range names {
		tasks = append(tasks, map[string]any{"id": name, "role": "implementer"})
	}
	return tasks
}

func TestAReportIsSettledTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newIssueActs(t, independentTasks("one", "two")...)
	settled := func(task, state string, body map[string]any) issueAct {
		launch, receipt := f.report(t, task)
		return settleAct(launch.attempt, receipt, state, body)
	}
	applied := settled("one", "applied", map[string]any{})
	f.requireSameRefusals(t, applied)
	f.requireSameWrite(t, "the application", applied, settled("two", "applied", map[string]any{}), f.Daemon)
	because := map[string]any{"reason": "The head moved after the report."}
	for _, internalFirst := range []bool{false, true} {
		stepped := newIssueActs(t)
		run, receipt := stepped.stepReport(t, "session-of-a-step")
		returned := settleAct(run, receipt, "returned", because)
		stepped.requireSameRefusals(t, returned)
		stepped.writeTwice(t, "the return", returned, internalFirst, stepped.Daemon)
	}

	path := applied.internal.path
	f.requireRefused(t, "an application with a reason", actForm{method: http.MethodPost, path: path, body: map[string]any{"state": "applied", "reason": "Because."}}, apicode.InvalidBody)
	f.requireRefused(t, "a return of an applied report", actForm{method: http.MethodPost, path: path, body: map[string]any{"state": "returned", "reason": "Too late."}}, apicode.RunReportConflict)
}

func endAct(launch boundLaunch, state, query string, old, sent map[string]any) issueAct {
	path := "/runs/" + launch.attempt + "/launches/1"
	act := issueAct{
		old:      actForm{method: http.MethodDelete, path: path + query},
		internal: actForm{method: http.MethodPost, path: path + "/end", body: apitest.WithFields(map[string]any{"state": state}, sent)},
	}
	if old != nil {
		act.old = actForm{method: http.MethodPut, path: path + "/execution", body: old}
	}
	return act
}

func TestALaunchEndsTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newIssueActs(t, independentTasks("retire", "retire-internal", "standing", "cancel", "cancel-internal", "misplaced", "misplaced-internal",
		"never", "never-internal", "stop", "stop-internal")...)

	retire := func(task string) issueAct { return endAct(f.launch(t, task), "retired", "", nil, nil) }
	first := retire("retire")
	f.requireSameRefusals(t, first)
	f.requireSameWrite(t, "the retirement", first, retire("retire-internal"), f.Daemon)

	standing, receipt := f.report(t, "standing")
	answer := apitest.DecodeBody[report.LaunchEndAnswer](t, apitest.WantStatus(t, "retire a launch whose report stands",
		f.at(t, endAct(standing, "retired", "", nil, nil), true, f.Daemon, ""), http.StatusOK))
	if answer.Receipt == nil || answer.Receipt.ID != receipt {
		t.Errorf("the retirement of a launch whose report stands answered %+v, want report %s", answer, receipt)
	}

	cancel := func(task string) issueAct {
		launch, _ := f.report(t, task)
		return endAct(launch, "cancelled", "?cancel=true", nil, nil)
	}
	f.requireSameWrite(t, "the cancellation of a launch whose report stands", cancel("cancel"), cancel("cancel-internal"), f.Daemon)

	misplaced := func(task string) issueAct {
		launch := boundLaunch{attempt: f.Take(t, task, f.Team), binding: uuid.NewString()}
		apitest.WantStatus(t, "confirm the placement of "+task, f.Call(t, http.MethodPut, "/runs/"+launch.attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "binding_id": launch.binding, "agent_key": task, "repository": apitest.SettlementRepo,
			"pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, launch.attempt),
		}), http.StatusOK)
		act := endAct(launch, "checkout_mismatch", "?result=checkout_mismatch", nil, map[string]any{"binding_id": launch.binding})
		act.old.binding = launch.binding
		return act
	}
	lost := misplaced("misplaced")
	another := lost
	another.old.binding, another.internal.body = uuid.NewString(), apitest.WithFields(lost.internal.body, map[string]any{"binding_id": uuid.NewString()})
	for _, internal := range []bool{false, true} {
		if code, _ := testserver.RefusalOf(t, f.at(t, another, internal, f.Daemon, "")); code != apicode.RunReportConflict.Name() {
			t.Errorf("a mismatch under another binding (internal: %t) was refused %s, want %s", internal, code, apicode.RunReportConflict.Name())
		}
	}
	f.requireSameWrite(t, "the checkout mismatch", lost, misplaced("misplaced-internal"), f.Daemon)

	seal := func(task string) issueAct {
		return endAct(boundLaunch{attempt: f.Take(t, task, f.Team)}, "sealed", "?downgrade=true", nil, nil)
	}
	f.requireSameWrite(t, "the seal of a launch that Dispatch never got", seal("never"), seal("never-internal"), f.Daemon)

	stop := func(task string) issueAct {
		launch := f.launch(t, task)
		proof := map[string]any{"team_run": f.Team, "binding_id": launch.binding, "ended_at": apitest.StepEnd,
			"scope_end": map[string]any{"kind": report.TaskScopeStopped, "session": launch.worker.Token, "generation": 1, "at": apitest.StepEnd}}
		return endAct(launch, "stopped", "", proof, proof)
	}
	stopped := stop("stop")
	f.requireSameRefusals(t, stopped)
	f.requireSameWrite(t, "the proof of the stop", stopped, stop("stop-internal"), f.Daemon)
	changed := apitest.WithFields(stopped.internal.body, map[string]any{"ended_at": apitest.StepEnd.Add(time.Hour)})
	f.requireRefused(t, "another proof than the recorded one", actForm{method: http.MethodPost, path: stopped.internal.path, body: changed}, apicode.RunReportConflict)
	apitest.WantStatus(t, "retire the launch after its stop", f.Serve(f.request(t, core.InternalPrefix, f.Issue.Key,
		actForm{method: http.MethodPost, path: stopped.internal.path, body: map[string]any{"state": "retired"}}, f.Daemon, "")), http.StatusOK)

	f.requireRefused(t, "a retirement that names a binding", actForm{method: http.MethodPost, path: stopped.internal.path,
		body: map[string]any{"state": "retired", "binding_id": uuid.NewString()}}, apicode.RunReportInput)
	f.requireRefused(t, "a retirement with a proof", actForm{method: http.MethodPost, path: stopped.internal.path,
		body: map[string]any{"state": "retired", "ended_at": apitest.StepEnd}}, apicode.InvalidBody)
}

const ranModel = "anthropic/claude-opus-5"

func (f issueActs) confirmation(t *testing.T, task string) (confirm issueAct, launch map[string]any) {
	t.Helper()
	attempt, binding := f.Take(t, task, f.Team), uuid.NewString()
	put := actForm{method: http.MethodPut, path: "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind, body: map[string]any{
		"team_run": f.Team, "session": "session-of-" + task, "binding_id": binding, "readiness_revision": f.LaunchRevision(t, attempt)}}
	return issueAct{old: put, internal: put}, map[string]any{"team_run": f.Team, "binding_id": binding}
}

func modelAct(confirm issueAct, launch map[string]any, model string) issueAct {
	path, _, _ := strings.Cut(confirm.internal.path, "?")
	body := apitest.WithFields(launch, map[string]any{"execution_model": model})
	return issueAct{old: actForm{method: http.MethodPut, path: path + "/execution", body: body}, internal: actForm{method: http.MethodPut, path: path, body: body}}
}

func TestALaunchIsConfirmedTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newIssueActs(t, independentTasks("one", "two")...)
	first, one := f.confirmation(t, "one")
	second, two := f.confirmation(t, "two")
	f.requireSameRefusals(t, first)
	f.requireSameWrite(t, "the confirmation", first, second, f.Daemon)

	f.requireSameRefusals(t, modelAct(first, one, ranModel))
	f.requireSameWrite(t, "the note of the model", modelAct(first, one, ranModel), modelAct(second, two, ranModel), f.Daemon)
	f.requireRefused(t, "another model than the noted one", modelAct(first, one, "anthropic/claude-sonnet-5").internal, apicode.RunReportConflict)
	f.requireRefused(t, "a model beside a session", actForm{method: http.MethodPut, path: modelAct(first, one, ranModel).internal.path,
		body: apitest.WithFields(one, map[string]any{"execution_model": ranModel, "session": "session-of-one"})}, apicode.InvalidBody)
}

func (f issueActs) wait(t *testing.T, task string) (declare, end issueAct) {
	t.Helper()
	launch, id := f.launch(t, task), uuid.NewString()
	proof := map[string]any{"task_key": "default/" + task, "attempt": launch.attempt, "launch": 1, "session": launch.worker.Token, "team_run": f.Team, "binding_id": launch.binding}
	declared := map[string]any{"task_wait": apitest.WithFields(proof, map[string]any{"waiting_on": "the review", "wake_at": time.Now().Add(time.Hour).UTC().Truncate(time.Second), "own_job": true})}
	ended := apitest.WithFields(proof, map[string]any{"end_reason": report.WaitEndMatched})
	put := func(path string, body map[string]any) actForm {
		return actForm{method: http.MethodPut, path: path, body: body}
	}
	return issueAct{put("/workflow/waits/"+id, declared), put("/waits/"+id, declared)},
		issueAct{put("/workflow/waits/"+id+"/acknowledgement", map[string]any{"task_wait": ended}), put("/waits/"+id, map[string]any{"state": "ended", "task_wait": ended})}
}

func TestATaskWaitIsKeptTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newIssueActs(t, independentTasks("one", "two")...)
	first, firstEnd := f.wait(t, "one")
	second, secondEnd := f.wait(t, "two")
	f.requireSameRefusals(t, first, "404")
	f.requireSameWrite(t, "the declaration", first, second, f.Daemon)
	f.requireSameRefusals(t, firstEnd, "404")
	f.requireSameWrite(t, "the end of the wait", firstEnd, secondEnd, f.Daemon)
	named := first.internal
	named.body = apitest.WithFields(first.internal.body, map[string]any{"state": "declared"})
	f.Serve(f.request(t, core.InternalPrefix, f.Issue.Key, named, f.Daemon, ""))
	f.requireRefused(t, "an answer that the caller took, with no state", actForm{method: http.MethodPut, path: first.internal.path,
		body: map[string]any{"answer_event_id": 7}}, apicode.InvalidBody)
	if open := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_waits where issue_key = $1 and ended_at is null`, f.Issue.Key); open != 0 {
		t.Errorf("a repeat of the declaration after the end left %d open waits, want none", open)
	}
}

// TestADaemonWhosePersonDoesNotSeeItsProjectKeepsAWaitTheSame is the write of a call with cases in a
// project that only its daemon's token opens: the case is chosen before Dispatch decides what the
// caller sees, so the two addresses must still answer alike.
func TestADaemonWhosePersonDoesNotSeeItsProjectKeepsAWaitTheSame(t *testing.T) {
	t.Parallel()
	f := newIssueActs(t, independentTasks("one", "two")...)
	first, firstEnd := f.wait(t, "one")
	second, secondEnd := f.wait(t, "two")
	daemon := daemonOfAStranger(t, f.RouteTour, f.Issue)

	f.requireSameRefusals(t, first, "404")
	f.requireSameWrite(t, "the declaration in a hidden project", first, second, daemon)
	f.requireSameWrite(t, "the end of the wait in a hidden project", firstEnd, secondEnd, daemon)
	if open := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_waits where issue_key = $1 and ended_at is null`, f.Issue.Key); open != 0 {
		t.Errorf("%d waits are open after both ended, want none", open)
	}
}

// TestADaemonWhosePersonDoesNotSeeItsProjectActsOnItsTasksTheSame is the same for each other call with
// cases about a task of the issue that the daemon's token sends.
func TestADaemonWhosePersonDoesNotSeeItsProjectActsOnItsTasksTheSame(t *testing.T) {
	t.Parallel()
	f := newIssueActs(t, independentTasks("confirm", "confirm-internal", "end", "end-internal", "settle", "settle-internal", "release", "release-internal")...)
	type pair struct {
		what          string
		first, second issueAct
	}
	confirm, launch := f.confirmation(t, "confirm")
	confirmInternal, launchInternal := f.confirmation(t, "confirm-internal")
	retire := func(task string) issueAct { return endAct(f.launch(t, task), "retired", "", nil, nil) }
	settle := func(task string) issueAct {
		reported, receipt := f.report(t, task)
		return settleAct(reported.attempt, receipt, "applied", map[string]any{})
	}
	release := func(task string) (closing, opening issueAct) {
		id := uuid.NewString()
		return releaseAct(task, "closed", map[string]any{"team_run": f.Team, "attempt": f.Take(t, task, f.Team), "release_id": id}),
			releaseAct(task, "open", map[string]any{"team_run": f.Team, "release_id": id, "ended": []any{}})
	}
	closing, opening := release("release")
	closingInternal, openingInternal := release("release-internal")
	pairs := []pair{
		{"the confirmation", confirm, confirmInternal},
		{"the note of the model", modelAct(confirm, launch, ranModel), modelAct(confirmInternal, launchInternal, ranModel)},
		{"the retirement", retire("end"), retire("end-internal")},
		{"the application of a report", settle("settle"), settle("settle-internal")},
		{"the close of a task", closing, closingInternal},
	}
	daemon := daemonOfAStranger(t, f.RouteTour, f.Issue)
	for _, each := range pairs {
		f.requireSameRefusals(t, each.first)
		f.requireSameWrite(t, each.what+" in a hidden project", each.first, each.second, daemon)
	}
	for index, act := range []issueAct{opening, openingInternal} {
		apitest.WantStatus(t, "open the task in a hidden project", f.at(t, act, index == 1, daemon, ""), http.StatusOK)
	}
}

// TestADaemonWhosePersonDoesNotSeeItsProjectSelectsAPlanTheSame is the same for the plan of the issue.
func TestADaemonWhosePersonDoesNotSeeItsProjectSelectsAPlanTheSame(t *testing.T) {
	t.Parallel()
	for _, internalFirst := range []bool{false, true} {
		f := newIssueActs(t)
		id, body := uuid.NewString(), map[string]any{"source": "default", "generation": 1, "tasks": independentTasks("one")}
		plan := issueAct{actForm{method: http.MethodPut, path: "/plans/" + id, body: body},
			actForm{method: http.MethodPut, path: "/plan", body: apitest.WithFields(body, map[string]any{"id": id})}}
		daemon := daemonOfAStranger(t, f.RouteTour, f.Issue)
		f.requireSameRefusals(t, plan)
		f.writeTwice(t, "the plan in a hidden project", plan, internalFirst, daemon)
	}
}
