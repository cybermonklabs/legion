//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueCallers struct {
	tour                                          *testserver.RouteTour
	daemon, otherDaemon, worker, person, stranger testserver.TourCaller
	hidden                                        string
}

func newIssueCallers(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, daemon testserver.TourCaller) issueCallers {
	t.Helper()
	hidden := tour.Issue(t).Key
	makeSightProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden))
	return issueCallers{
		tour: tour, daemon: daemon, hidden: hidden,
		otherDaemon: testserver.OutageByItsDaemon(t, tour, tour.Project(t), nil).As,
		worker:      testserver.PeopleSession(t, tour, issue, "session-without-the-right"),
		person:      testserver.TourPerson("alice"),
		stranger:    testserver.TourPerson("mallory"),
	}
}

func (callers issueCallers) send(t *testing.T, public, internal string, caller testserver.TourCaller, body any, key string) func(string) *http.Request {
	return func(path string) *http.Request {
		t.Helper()
		method := public
		if strings.HasPrefix(path, core.InternalPrefix+"/") {
			method = internal
		}
		return callers.tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}}),
			testserver.TourRequest{As: caller, Body: body}, key)
	}
}

type issueTarget struct {
	issue, public, internal string
	requests                []addressedRequest
}

func (callers issueCallers) requireSame(t *testing.T, targets ...issueTarget) {
	t.Helper()
	for _, target := range targets {
		requireSameAnswers(t, callers.tour.Serve, "/api/v2/issues/"+target.issue+target.public, "/api/internal/issues/"+target.issue+target.internal, target.requests)
	}
}

func (callers issueCallers) requireRepeated(t *testing.T, what string, first *httptest.ResponseRecorder, repeat *http.Request) {
	t.Helper()
	answer := callers.tour.Serve(repeat)
	if answer.Code != first.Code || !apitest.Replayed(answer) || answer.Body.String() != first.Body.String() {
		t.Errorf("%s answered %d %s (replayed: %t), want the first answer again: %d %s",
			what, answer.Code, answer.Body.String(), apitest.Replayed(answer), first.Code, first.Body.String())
	}
}

func (callers issueCallers) requireWrittenOnce(t *testing.T, what, first, other string, at func(string) *http.Request) {
	t.Helper()
	wrote := apitest.WantStatus(t, what, callers.tour.Serve(at(first)), http.StatusOK)
	repeat := apitest.WantStatus(t, "the repeat of "+what+" at the other address", callers.tour.Serve(at(other)), http.StatusOK)
	again := apitest.WantStatus(t, "the repeat of "+what, callers.tour.Serve(at(first)), http.StatusOK)
	if stored, sent := withoutRecipients(t, repeat), withoutRecipients(t, wrote); stored != sent {
		t.Errorf("the repeat of %s answered %s at %s, want what the write answered at %s: %s", what, stored, other, first, sent)
	}
	if repeat.Body.String() != again.Body.String() {
		t.Errorf("the repeat of %s answered %s at %s, want its answer at %s: %s", what, repeat.Body.String(), other, first, again.Body.String())
	}
}

func withoutRecipients(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	fields := apitest.DecodeBody[map[string]any](t, response)
	delete(fields, "write_recipients")
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the answer without its recipients: %v", err)
	}
	return string(encoded)
}

func missingIssueBeside(issue string) string { return core.LegionProjectOfForTest(issue) + "-9999" }

type planWrites struct {
	rig     testserver.TaskWorkflowRig
	callers issueCallers
}

func newPlanWrites(t *testing.T) planWrites {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	return planWrites{rig: rig, callers: newIssueCallers(t, rig.RouteTour, rig.Issue, rig.Daemon)}
}

func (f planWrites) put(t *testing.T, caller testserver.TourCaller, id string, body map[string]any, key string) func(string) *http.Request {
	return func(path string) *http.Request {
		t.Helper()
		sent := body
		if strings.HasPrefix(path, core.InternalPrefix+"/") {
			sent = apitest.WithFields(body, map[string]any{"id": id})
		}
		return f.callers.send(t, http.MethodPut, http.MethodPut, caller, sent, key)(path)
	}
}

func (f planWrites) paths(id string) (public, internal string) {
	on := "/issues/" + f.rig.Issue.Key
	return "/api/v2" + on + "/plans/" + id, core.InternalPrefix + on + "/plan"
}

func (f planWrites) selected(t *testing.T) *workflowstore.Plan {
	t.Helper()
	plan, err := workflowstore.NewestPlan(t.Context(), f.rig.Database.Pool, f.rig.Issue.Key)
	if err != nil {
		t.Fatalf("read the issue's selected plan: %v", err)
	}
	return plan
}

func defaultTaskPlan(tasks ...map[string]any) map[string]any {
	return map[string]any{"source": "default", "generation": 1, "tasks": tasks}
}

func TestThePlanIsSelectedTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newPlanWrites(t)
	id := uuid.NewString()
	plan := defaultTaskPlan(map[string]any{"id": "one", "role": "implementer"}, map[string]any{"id": "two", "role": "tester", "needs": []string{"one"}})
	put := func(caller testserver.TourCaller, body map[string]any) func(string) *http.Request {
		return f.put(t, caller, id, body, "")
	}
	noGeneration := apitest.WithFields(plan, map[string]any{"generation": 0})
	loop := defaultTaskPlan(map[string]any{"id": "one", "role": "implementer", "needs": []string{"two"}}, map[string]any{"id": "two", "role": "tester", "needs": []string{"one"}})
	fromDaemon := apitest.WithFields(plan, map[string]any{"actor": map[string]string{"kind": "session", "id": core.LegionDaemonSessionOfForTest(f.rig.Issue.Key)}})
	const internal = "/plan"
	f.callers.requireSame(t,
		issueTarget{f.rig.Issue.Key, "/plans/" + id, internal, []addressedRequest{
			{"another project's daemon", http.StatusForbidden, apicode.StepWriter.Name(), put(f.callers.otherDaemon, plan)},
			{"a person", http.StatusForbidden, apicode.StepWriter.Name(), put(f.callers.person, plan)},
			{"a session that is no daemon", http.StatusForbidden, apicode.StepWriter.Name(), put(f.callers.worker, plan)},
			{"the deployment's shared token", http.StatusForbidden, apicode.StepWriter.Name(), put(testserver.TourBearer("agent-token"), fromDaemon)},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), put(testserver.TourCaller{}, plan)},
			{"a generation below 1", http.StatusBadRequest, apicode.PlanInput.Name(), put(f.callers.daemon, noGeneration)},
			{"two tasks that need each other", http.StatusBadRequest, apicode.PlanInput.Name(), put(f.callers.daemon, loop)},
		}},
		issueTarget{f.rig.Issue.Key, "/plans/not-a-uuid", internal, []addressedRequest{
			{"an id that is no UUID", http.StatusBadRequest, apicode.PlanInput.Name(), f.put(t, f.callers.daemon, "not-a-uuid", plan, "")},
		}},
		issueTarget{f.callers.hidden, "/plans/" + id, internal, []addressedRequest{
			{"a daemon, of a hidden issue", http.StatusForbidden, apicode.ProjectScope.Name(), put(f.callers.daemon, plan)},
			{"a person who does not see the issue", http.StatusForbidden, apicode.StepWriter.Name(), put(f.callers.stranger, plan)},
		}},
		issueTarget{missingIssueBeside(f.rig.Issue.Key), "/plans/" + id, internal, []addressedRequest{
			{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), put(f.callers.daemon, plan)},
		}},
	)

	atPublic, atPlan := f.paths(id)
	f.callers.requireWrittenOnce(t, "the plan at the public address", atPublic, atPlan, put(f.callers.daemon, plan))
	another := newPlanWrites(t)
	public, atInternal := another.paths(strings.ToUpper(id))
	for _, sent := range []struct {
		name, path string
		put        func(string) *http.Request
	}{
		{"the plan at the internal address first, its id in capitals", atInternal, another.put(t, another.callers.daemon, strings.ToUpper(id), plan, "")},
		{"its repeat at the public address", public, another.put(t, another.callers.daemon, id, plan, "")},
	} {
		answer := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, sent.name, another.rig.Serve(sent.put(sent.path)), http.StatusOK))
		if answer.ID != id || len(answer.Tasks) != 2 || answer.Tasks[1].Role != "tester" {
			t.Errorf("%s answered %+v, want plan %s with its two tasks", sent.name, answer, id)
		}
	}
	if events := apitest.PlanEventsOf(t, another.rig.Database, another.rig.Issue.Key); len(events) != 1 {
		t.Errorf("the plan and its repeat left %d plan events, want one", len(events))
	}

	key := uuid.NewString()
	next := apitest.WithFields(plan, map[string]any{"generation": 2})
	nextID := uuid.NewString()
	first := apitest.WantStatus(t, "select a plan under a key", another.rig.Serve(another.put(t, another.callers.daemon, nextID, next, key)(atInternal)), http.StatusOK)
	another.callers.requireRepeated(t, "the repeat under the key", first, another.put(t, another.callers.daemon, nextID, next, key)(atInternal))
	nextPublic, _ := another.paths(nextID)
	another.callers.requireRepeated(t, "the repeat at the public address", first, another.put(t, another.callers.daemon, nextID, next, key)(nextPublic))

	later, laterID, laterKey := apitest.WithFields(plan, map[string]any{"generation": 3}), uuid.NewString(), uuid.NewString()
	laterPublic, _ := another.paths(laterID)
	first = apitest.WantStatus(t, "select a plan under a key at the public address", another.rig.Serve(another.put(t, another.callers.daemon, laterID, later, laterKey)(laterPublic)), http.StatusOK)
	another.callers.requireRepeated(t, "its repeat at the internal address", first, another.put(t, another.callers.daemon, laterID, later, laterKey)(atInternal))
}

func TestAnOlderPlanNeverReplacesANewerOneAtTheInternalAddress(t *testing.T) {
	t.Parallel()
	f := newPlanWrites(t)
	document := testserver.CreateIssueDocument(t, f.rig.Handler, f.rig.Issue.Key, "plan.md", ":::plan_task{#work role=\"implementer\"}\nBuild the parser.\n:::\n")
	apitest.EditToVersion(t, f.rig.Handler, document.ID, 2, map[string]any{"op": "replace", "find": "Build the parser.", "with": "Build the parser and its tests."})
	id := uuid.NewString()
	public, internal := f.paths(id)
	version := func(number int) map[string]any {
		return map[string]any{"source": "owner", "generation": 1, "artifact_id": document.ID, "version": number,
			"tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
	}
	newer := apitest.WantStatus(t, "select version 2", f.rig.Serve(f.put(t, f.callers.daemon, id, version(2), "")(internal)), http.StatusOK)
	for name, sent := range map[string]*http.Request{
		"version 1":                            f.put(t, f.callers.daemon, id, version(1), "")(internal),
		"version 1 at the public address":      f.put(t, f.callers.daemon, id, version(1), "")(public),
		"a delayed default plan of the run":    f.put(t, f.callers.daemon, uuid.NewString(), defaultTaskPlan(map[string]any{"id": "planning", "role": "planner"}), "")(internal),
		"version 2 again, as its first answer": f.put(t, f.callers.daemon, id, version(2), "")(internal),
	} {
		answer := apitest.WantStatus(t, "send "+name+" after version 2", f.rig.Serve(sent), http.StatusOK)
		if stands := withoutRecipients(t, newer); withoutRecipients(t, answer) != stands {
			t.Errorf("%s after version 2 answered %s, want the plan as it stands: %s", name, answer.Body.String(), stands)
		}
	}
	if plan := f.selected(t); plan == nil || plan.ID != id || plan.Document == nil || plan.Document.Version != 2 || plan.Tasks[0].Text != "Build the parser and its tests." {
		t.Errorf("the issue's plan is %+v, want version 2 of plan %s", plan, id)
	}
}

func TestACancellationAnswersTheSameAtBothPlanAddresses(t *testing.T) {
	t.Parallel()
	f := newPlanWrites(t)
	keep, drop := map[string]any{"id": "keep", "role": "implementer"}, map[string]any{"id": "drop", "role": "implementer"}
	f.rig.SetPlan(t, keep, drop)
	id := uuid.NewString()
	public, internal := f.paths(id)
	removal := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep},
		"cancellations": []map[string]string{{"task": "drop", "reason": "The work is outside this issue."}}}
	first := apitest.WantStatus(t, "cancel a task at the internal address", f.rig.Serve(f.put(t, f.callers.daemon, id, removal, "")(internal)), http.StatusOK)
	for name, path := range map[string]string{"the internal address": internal, "the public address": public} {
		again := apitest.WantStatus(t, "repeat the cancellation at "+name, f.rig.Serve(f.put(t, f.callers.daemon, id, removal, "")(path)), http.StatusOK)
		if again.Body.String() != first.Body.String() {
			t.Errorf("the repeat at %s answered %s, want the first answer %s", name, again.Body.String(), first.Body.String())
		}
	}
	if plan := f.selected(t); plan == nil || plan.ID != id || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "keep" {
		t.Errorf("the issue's plan is %+v, want the kept task alone", plan)
	}
}

func TestATextEditChecksTheCurrentHolderAtTheInternalAddress(t *testing.T) {
	t.Parallel()
	f := newPlanWrites(t)
	rig, issue := f.rig, f.rig.Issue.Key
	const oldText, newText = "Build the parser.", "Build the parser and explain the grammar."
	document := testserver.CreateIssueDocument(t, rig.Handler, issue, "plan.md", ":::plan_task{#build steps=\"implementer\"}\n"+oldText+"\n:::\n")
	apitest.EditToVersion(t, rig.Handler, document.ID, 2, map[string]any{"op": "replace", "find": oldText, "with": newText})
	team := testserver.ActivateTaskTeam(t, rig)
	custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan's holder",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if custody == nil || custody.Attempt == "" {
		t.Fatalf("the team holds no plan attempt: %+v", custody)
	}
	id, imported := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": imported,
		"plan": map[string]any{"id": id, "source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{{"id": "build", "role": "implementer", "text": oldText, "merges": false}}},
		"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
	}), imported, id, 1)
	edit := func(session string) map[string]any {
		return map[string]any{"source": "owner", "plan_group": "owner", "generation": 1, "tasks": []any{},
			"artifact_id": document.ID, "previous_version": 1, "version": 2, "plan_attempt": custody.Attempt, "architect_session": session}
	}
	const holder, replacement = "session-architect", "session-architect-replacement"
	public, internal := f.paths(id)
	key := uuid.NewString()
	first := apitest.WantStatus(t, "select the new text at the internal address", rig.Serve(f.put(t, f.callers.daemon, id, edit(holder), key)(internal)), http.StatusOK)
	if plan := apitest.DecodeBody[model.PlanRecord](t, first); plan.Version == nil || *plan.Version != 2 || plan.Tasks[0].Text != newText {
		t.Fatalf("the edit answered %+v, want version 2 with its text", plan)
	}
	callers := []addressedRequest{
		{"the holder's repeat", http.StatusOK, "", f.put(t, f.callers.daemon, id, edit(holder), "")},
		{"an edit of another base", http.StatusConflict, apicode.RunReportConflict.Name(), f.put(t, f.callers.daemon, id, apitest.WithFields(edit(holder), map[string]any{"previous_version": 2, "version": 3, "generation": 2}), "")},
		{"an edit with no later version", http.StatusBadRequest, apicode.PlanInput.Name(), f.put(t, f.callers.daemon, id, apitest.WithFields(edit(holder), map[string]any{"previous_version": 2}), "")},
	}
	requireSameAnswers(t, rig.Serve, public, internal, callers)
	apitest.WantStatus(t, "replace the architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
		"holders": []map[string]any{{"role": "architect", "session": replacement}},
	}), http.StatusOK)
	requireSameAnswers(t, rig.Serve, public, internal, []addressedRequest{
		{"the old holder under its key", http.StatusForbidden, apicode.RunReportForbidden.Name(), f.put(t, f.callers.daemon, id, edit(holder), key)},
		{"the new holder", http.StatusOK, "", f.put(t, f.callers.daemon, id, edit(replacement), "")},
	})
}
