//go:build testhooks

package issues_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

type outsideTaskRig struct {
	source, holder, contributor testserver.TaskWorkflowRig
	produce                     string
}

func newOutsideTaskRig(t *testing.T) outsideTaskRig {
	t.Helper()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	selected := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "workflow.md",
		"The plan.\n\n:::plan_task{#produce}\nProduce the work.\n:::\n")
	apitest.WantStatus(t, "select the plan document", source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{apitest.GraphTask("produce")}}), http.StatusOK)
	holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	contributor, contributing := testserver.ActiveTaskTeam(t, source.RouteTour)
	for _, taker := range []string{holder.Issue.Key, contributor.Issue.Key} {
		if core.LegionProjectOfForTest(taker) == core.LegionProjectOfForTest(source.Issue.Key) {
			t.Fatalf("the team issue %s is in the project of the source %s, want another project", taker, source.Issue.Key)
		}
	}
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source workflow",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if workflow.PlanCustody == nil {
		t.Fatalf("no plan task in the source workflow: %+v", workflow)
	}
	apitest.WantStatus(t, "the holding team takes the source plan", source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon,
		apitest.OutsideTaskTakeBody(holder.Issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK)
	tasks := source.Snapshot(t).Plan.Tasks
	if len(tasks) != 1 || tasks[0].BlockID == "" || !strings.HasPrefix(tasks[0].BlockID, source.Issue.Key+"/") {
		t.Fatalf("the selected plan names produce by no key of %s: %+v", source.Issue.Key, tasks)
	}
	apitest.WantStatus(t, "the contributing team takes produce", source.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(tasks[0].BlockID)+"/take",
		contributor.Daemon, apitest.OutsideTaskTakeBody(contributor.Issue.Key, contributing, source.Revision(t, "produce"), "acme/source", "implementer")), http.StatusOK)
	return outsideTaskRig{source: source, holder: holder, contributor: contributor, produce: tasks[0].BlockID}
}

// The daemon names the task of a task graph by its key: default/<id>, @plan, or the key of a task of
// a plan document, <issue>/<document>#<task>@<version>. Each is recorded and served as sent, and names
// no other issue. A task_issue that is the issue itself is the issue's own task, held as no task_issue,
// so a repeat that leaves it out answers the same event.
func TestTheDaemonRecordsAFailureOfATaskOfItsOwnGraphByTheTasksKey(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	keys := []string{"default/planner", "@plan", issue + "/workflow-md#produce@1", "generated/tester/2/default/planner"}
	for i, task := range keys {
		answer := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, map[string]any{
			"kind": "process_lost", "role": "implementer", "task": task, "cause": "died", "launch": i + 1, "at": "2026-12-01T10:00:00Z",
		}), http.StatusCreated, "the failure of task "+task)
		if answer.Failure.Task != task || answer.Failure.TaskIssue != "" {
			t.Errorf("the failure of task %q answered task %q of issue %q, want the task as sent and no other issue", task, answer.Failure.Task, answer.Failure.TaskIssue)
		}
	}
	own := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, map[string]any{
		"kind": "process_lost", "role": "planner", "task": "@plan", "task_issue": issue, "cause": "died", "launch": 9, "at": "2026-12-01T10:00:00Z",
	}), http.StatusCreated, "the failure of the issue's own @plan naming the issue")
	if own.Failure.TaskIssue != "" {
		t.Errorf("the failure that names its own issue as task_issue holds task_issue %q, want none", own.Failure.TaskIssue)
	}
	repeat := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, map[string]any{
		"kind": "process_lost", "role": "planner", "task": "@plan", "cause": "died", "launch": 9, "at": "2026-12-01T10:00:00Z",
	}), http.StatusOK, "the same failure with no task_issue")
	if repeat.EventID != own.EventID {
		t.Errorf("the repeat answered event %d, want %d", repeat.EventID, own.EventID)
	}
	failures := roleFailedEvents(t, handler, issue)
	if len(failures) != len(keys)+1 {
		t.Fatalf("the events of %s hold %d failures, want %d: %+v", issue, len(failures), len(keys)+1, failures)
	}
	for i, failure := range failures[:len(keys)] {
		if failure.Payload.Task != keys[i] {
			t.Errorf("event %d serves task %q, want %q", i, failure.Payload.Task, keys[i])
		}
		if _, held := failure.Members["task_issue"]; held {
			t.Errorf("event %d of the issue's own task holds task_issue %s", i, failure.Members["task_issue"])
		}
	}
}

// A team's daemon records the lost process of a task of another issue, which its team took, by the
// task's key and the issue that holds it. A daemon that sends the key alone, as a daemon older than
// task_issue does, records the same failure, since the key names the issue that holds the task. The
// outside @plan is another failure than the team issue's own @plan at the same role, launch and kind,
// and a repeat of either answers its own event. A reader who may not see the project of the issue that
// holds the task sees the failure without task and task_issue; a reader who may see it sees both.
func TestAFailureOfAnOutsideTaskNamesTheIssueThatHoldsIt(t *testing.T) {
	t.Parallel()
	rig := newOutsideTaskRig(t)
	owner, team := rig.source.Issue.Key, rig.holder.Issue.Key
	plan := func(taskIssue string) map[string]any {
		failure := map[string]any{"kind": "process_lost", "role": "planner", "task": "@plan", "cause": "died", "launch": 1, "at": "2026-12-01T10:00:00Z"}
		if taskIssue != "" {
			failure["task_issue"] = taskIssue
		}
		return failure
	}
	own := recordedRoleFailure(t, sendRoleFailure(t, rig.source.Handler, team, nil, plan("")), http.StatusCreated, "the team issue's own @plan")
	outside := recordedRoleFailure(t, sendRoleFailure(t, rig.source.Handler, team, nil, plan(owner)), http.StatusCreated, "the outside @plan")
	if outside.EventID == own.EventID || outside.Failure.Task != "@plan" || outside.Failure.TaskIssue != owner {
		t.Errorf("the outside @plan answered event %d holding %+v, want an event of its own beside %d naming task @plan of %s",
			outside.EventID, outside.Failure, own.EventID, owner)
	}
	if again := recordedRoleFailure(t, sendRoleFailure(t, rig.source.Handler, team, nil, plan(owner)), http.StatusOK, "the outside @plan again"); again.EventID != outside.EventID {
		t.Errorf("the repeat of the outside @plan answered event %d, want %d", again.EventID, outside.EventID)
	}
	if again := recordedRoleFailure(t, sendRoleFailure(t, rig.source.Handler, team, nil, plan("")), http.StatusOK, "the own @plan again"); again.EventID != own.EventID {
		t.Errorf("the repeat of the team issue's own @plan answered event %d, want %d", again.EventID, own.EventID)
	}
	if failures := roleFailedEvents(t, rig.source.Handler, team); len(failures) != 2 {
		t.Errorf("the events of %s hold %d failures, want the own and the outside @plan: %+v", team, len(failures), failures)
	}

	contributor := rig.contributor.Issue.Key
	produced := recordedRoleFailure(t, sendRoleFailure(t, rig.source.Handler, contributor, nil, map[string]any{
		"kind": "process_lost", "role": "implementer", "task": rig.produce, "task_issue": owner, "session": "ses-implementer",
		"cause": "died", "launch": 1, "at": "2026-12-01T10:00:00Z",
	}), http.StatusCreated, "the lost process of the outside task "+rig.produce)
	if produced.Failure.Task != rig.produce || produced.Failure.TaskIssue != owner {
		t.Errorf("the outside task's failure answered task %q of %q, want %q of %s", produced.Failure.Task, produced.Failure.TaskIssue, rig.produce, owner)
	}
	keyAlone := recordedRoleFailure(t, sendRoleFailure(t, rig.source.Handler, contributor, nil, map[string]any{
		"kind": "process_lost", "role": "implementer", "task": rig.produce, "session": "ses-implementer",
		"cause": "died", "launch": 1, "at": "2026-12-01T10:00:00Z",
	}), http.StatusOK, "the same failure by the task's key alone")
	if keyAlone.EventID != produced.EventID || keyAlone.Failure.TaskIssue != owner {
		t.Errorf("the failure by the key alone answered event %d of task issue %q, want event %d of %s", keyAlone.EventID, keyAlone.Failure.TaskIssue, produced.EventID, owner)
	}

	testserver.MakeProjectPrivate(t, rig.source.Database, *api.ServerDepsForTest(rig.source.Served), core.LegionProjectOfForTest(owner))
	for _, reader := range []struct {
		login string
		sees  bool
	}{{"alice", true}, {"bob", false}} {
		failures := roleFailedEventsAs(t, rig.source.Handler, contributor, reader.login)
		if len(failures) != 1 || failures[0].ID != produced.EventID {
			t.Fatalf("%s reads the failures %+v of %s, want event %d", reader.login, failures, contributor, produced.EventID)
		}
		served := failures[0]
		if served.Payload.Kind != "process_lost" || served.Payload.Role != "implementer" || served.Payload.Launch != 1 {
			t.Errorf("%s reads the failure %+v, want its kind, role and launch", reader.login, served.Payload)
		}
		_, task := served.Members["task"]
		_, taskIssue := served.Members["task_issue"]
		if reader.sees && (served.Payload.Task != rig.produce || served.Payload.TaskIssue != owner) {
			t.Errorf("%s, who may see %s, reads task %q of %q, want %q of %s", reader.login, owner, served.Payload.Task, served.Payload.TaskIssue, rig.produce, owner)
		}
		if !reader.sees && (task || taskIssue) {
			t.Errorf("%s, who may not see %s, reads task %s and task_issue %s", reader.login, owner, served.Members["task"], served.Members["task_issue"])
		}
	}
}

// The issue that holds a task is task_issue or, where task_issue is absent or the issue itself, the
// issue whose key begins the task key. Where no team of the issue took that task of that issue, the
// failure is refused with 400 INVALID_BODY and nothing is recorded; an owner that does not exist and
// one in a project the daemon may not see answer alike.
func TestAFailureOfATaskTheTeamDidNotTakeIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOutsideTaskRig(t)
	team := rig.holder.Issue.Key
	hidden := rig.source.RouteTour.Issue(t).Key
	hiddenProject := core.LegionProjectOfForTest(hidden)
	testserver.MakeProjectPrivate(t, rig.source.Database, *api.ServerDepsForTest(rig.source.Served), hiddenProject)
	missing := apitest.NextIssueKey(t, rig.source.Database, hiddenProject)
	events := issueEventCount(t, rig.source.Database, team)
	answers := map[string]string{}
	owner := rig.source.Issue.Key
	for _, refused := range []struct{ what, task, sent, owner string }{
		{"an owner that does not exist", "@plan", missing, missing},
		{"an owner the daemon may not see", "@plan", hidden, hidden},
		{"a task of the owner that the team did not take", rig.produce, owner, owner},
		{"a task the owner does not hold", "default/absent", owner, owner},
		{"the key alone of a task of the owner that the team did not take", rig.produce, "", owner},
		{"that key beside the team issue as task_issue", rig.produce, team, owner},
		{"that key in lower case", strings.ToLower(rig.produce), "", strings.ToLower(owner)},
		{"a key of an owner that does not exist", missing + "/workflow-md#produce@1", "", missing},
	} {
		failure := map[string]any{"kind": "process_lost", "role": "planner", "task": refused.task, "cause": "died", "launch": 1, "at": "2026-12-01T10:00:00Z"}
		if refused.sent != "" {
			failure["task_issue"] = refused.sent
		}
		response := sendRoleFailure(t, rig.source.Handler, team, nil, failure)
		code, text := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_BODY" || !strings.Contains(text, refused.owner) {
			t.Errorf("%s answered %d %s %q, want 400 INVALID_BODY naming %s", refused.what, response.Code, code, text, refused.owner)
		}
		answers[refused.what] = strings.ReplaceAll(text, refused.owner, "<owner>")
	}
	if a, b := answers["an owner that does not exist"], answers["an owner the daemon may not see"]; a != b {
		t.Errorf("an owner that does not exist answered %q and one the daemon may not see %q, want one answer", a, b)
	}
	if after := issueEventCount(t, rig.source.Database, team); after != events {
		t.Errorf("%s holds %d events after the refused failures, want the %d it held before them", team, after, events)
	}
}

// A task is a task id or a task key: text of at most 2048 bytes with no control character. A
// task_issue is an issue key beside a task. Any other is refused with 400 INVALID_BODY, and nothing is
// recorded.
func TestAFailureOfATaskOutsideItsFormIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	failure := func(fields map[string]any) map[string]any {
		body := map[string]any{"kind": "process_lost", "role": "implementer", "cause": "died", "launch": 1, "at": "2026-12-01T10:00:00Z"}
		for name, value := range fields {
			body[name] = value
		}
		return body
	}
	longest := issue + "/workflow-md#" + strings.Repeat("a", 2048-len(issue+"/workflow-md#@1")) + "@1"
	recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, failure(map[string]any{"task": longest})), http.StatusCreated, "a task key of 2048 bytes")
	events := issueEventCount(t, database, issue)
	for what, fields := range map[string]map[string]any{
		"a task key with a newline":           {"task": "default/plan\nner"},
		"a task key with a control character": {"task": "default/plan\u0007ner"},
		"a task key of 2049 bytes":            {"task": longest + "a"},
		"a task_issue with no task":           {"task_issue": issue},
		"a task_issue that is no issue key":   {"task": "@plan", "task_issue": strings.ToLower(issue)},
	} {
		response := sendRoleFailure(t, handler, issue, nil, failure(fields))
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_BODY" {
			t.Errorf("%s answered %d %s %q, want 400 INVALID_BODY", what, response.Code, code, text)
		}
	}
	if after := issueEventCount(t, database, issue); after != events {
		t.Errorf("%s holds %d events after the refused failures, want the %d it held before them", issue, after, events)
	}
}
