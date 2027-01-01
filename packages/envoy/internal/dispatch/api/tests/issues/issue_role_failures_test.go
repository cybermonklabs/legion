//go:build testhooks

package issues_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// roleFailureAnswer is the answer of POST /api/v2/issues/{key}/role-failures.
type roleFailureAnswer struct {
	Issue     string                            `json:"issue"`
	EventID   int64                             `json:"event_id"`
	Seq       int                               `json:"seq"`
	CreatedAt time.Time                         `json:"created_at"`
	Failure   model.IssueRoleFailedEventPayload `json:"failure"`
}

type roleFailedEvent struct {
	core.ScopedEvent
	Payload model.IssueRoleFailedEventPayload
	Members map[string]json.RawMessage
}

// sendRoleFailure sends failure to the issue's route on the shared token, as the actor the body
// names: the issue's daemon where actor is nil.
func sendRoleFailure(t *testing.T, handler http.Handler, issue string, actor any, failure map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if actor == nil {
		actor = apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue))
	}
	body := map[string]any{"actor": actor}
	maps.Copy(body, failure)
	return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/role-failures", body)
}

func recordedRoleFailure(t *testing.T, response *httptest.ResponseRecorder, status int, what string) roleFailureAnswer {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s answered %d %s, want %d", what, response.Code, response.Body.String(), status)
	}
	return apitest.DecodeBody[roleFailureAnswer](t, response)
}

// roleFailedEvents reads the issue.role_failed events of issue through the issue's own events read,
// as a person reads them.
func roleFailedEvents(t *testing.T, handler http.Handler, issue string) []roleFailedEvent {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the events of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var failures []roleFailedEvent
	for _, event := range apitest.DecodeBody[core.Page[core.ScopedEvent]](t, response).Items {
		if event.Type != model.IssueRoleFailedEventType {
			continue
		}
		served, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatalf("encode the served payload of event %d: %v", event.ID, err)
		}
		failure := roleFailedEvent{ScopedEvent: event}
		if err := json.Unmarshal(served, &failure.Payload); err != nil {
			t.Fatalf("decode the agent failure of event %d: %v (%s)", event.ID, err, served)
		}
		if err := json.Unmarshal(served, &failure.Members); err != nil {
			t.Fatalf("decode the members of event %d: %v (%s)", event.ID, err, served)
		}
		failures = append(failures, failure)
	}
	return failures
}

func issueEventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the events of %s: %v", issue, err)
	}
	return count
}

func sameRoleFailure(a, b model.IssueRoleFailedEventPayload) bool {
	return a.Key == b.Key && a.Kind == b.Kind && a.Role == b.Role && a.Task == b.Task && a.Session == b.Session &&
		a.Cause == b.Cause && a.Detail == b.Detail && a.Launch == b.Launch && a.At.Equal(b.At)
}

// The issue's daemon records an agent that never started (start_failed) and an agent whose process
// it lost (process_lost). Each is one issue.role_failed event, which the issue's own events read
// serves with the issue's other events: the failure as the daemon sent it, its time in UTC, as the
// daemon's session, notifying nobody. A failure that names no task, session or detail holds none.
func TestTheIssuesDaemonRecordsEachKindOfAgentFailure(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)

	started := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, map[string]any{
		"kind": "start_failed", "role": "implementer", "task": "wire-the-reader", "cause": "launch_refused",
		"detail": "the provider refused the launch", "launch": 1, "at": "2026-12-01T10:00:00Z",
	}), http.StatusCreated, "the record of an agent that never started")
	lost := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, map[string]any{
		"kind": "process_lost", "role": "tester", "session": "ses-tester", "cause": "died", "launch": 2,
		"at": "2026-12-01T12:30:00+01:00",
	}), http.StatusCreated, "the record of an agent whose process was lost")

	want := []roleFailureAnswer{
		{Issue: issue, EventID: started.EventID, Seq: started.Seq, Failure: model.IssueRoleFailedEventPayload{
			Key: issue, Kind: model.RoleFailureStartFailed, Role: "implementer", Task: "wire-the-reader", Cause: "launch_refused",
			Detail: "the provider refused the launch", Launch: 1, At: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		}},
		{Issue: issue, EventID: lost.EventID, Seq: lost.Seq, Failure: model.IssueRoleFailedEventPayload{
			Key: issue, Kind: model.RoleFailureProcessLost, Role: "tester", Session: "ses-tester", Cause: "died",
			Launch: 2, At: time.Date(2026, 12, 1, 11, 30, 0, 0, time.UTC),
		}},
	}
	for i, answer := range []roleFailureAnswer{started, lost} {
		if answer.Issue != issue || answer.EventID < 1 || answer.Seq < 1 || answer.CreatedAt.IsZero() || !sameRoleFailure(answer.Failure, want[i].Failure) {
			t.Errorf("record %d answered %+v, want the failure %+v of %s with its event", i, answer, want[i].Failure, issue)
		}
	}
	if lost.Seq <= started.Seq || lost.EventID <= started.EventID {
		t.Errorf("the second record is event %d at seq %d, after event %d at seq %d", lost.EventID, lost.Seq, started.EventID, started.Seq)
	}

	failures := roleFailedEvents(t, handler, issue)
	if len(failures) != len(want) {
		t.Fatalf("the events of %s hold %d issue.role_failed events after two records, want %d: %+v", issue, len(failures), len(want), failures)
	}
	for i, failure := range failures {
		if failure.ID != want[i].EventID || failure.Seq != want[i].Seq || !sameRoleFailure(failure.Payload, want[i].Failure) {
			t.Errorf("event %d is %d at seq %d holding %+v, want %d at seq %d holding %+v",
				i, failure.ID, failure.Seq, failure.Payload, want[i].EventID, want[i].Seq, want[i].Failure)
		}
		if failure.IssueKey == nil || *failure.IssueKey != issue {
			t.Errorf("event %d names the issue %v, want %s", i, failure.IssueKey, issue)
		}
		if failure.Actor.Kind != "session" || failure.Actor.ID != "legion-daemon:ACME" {
			t.Errorf("event %d was written by %s:%s, want session:legion-daemon:ACME", i, failure.Actor.Kind, failure.Actor.ID)
		}
		if failure.Notify {
			t.Errorf("event %d notifies, want it to wake nobody", i)
		}
	}
	for _, member := range []string{"task", "detail"} {
		if _, held := failures[1].Members[member]; held {
			t.Errorf("the process_lost event holds %s %s, which its record did not name", member, failures[1].Members[member])
		}
	}
	if _, held := failures[0].Members["session"]; held {
		t.Errorf("the start_failed event holds session %s, which its record did not name", failures[0].Members["session"])
	}
}

// A failure sent while another process holds its issue past the limit of a wait is refused with
// EDIT_QUEUE_FULL and recorded nowhere, and the same failure is recorded once the issue is free.
//
// Control: with core.OwnerBusyRefusal out of the route's row, the run of this package fails and
// names the route and the code.
func TestAnAgentFailureOfABusyIssueIsToldToTryAgain(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	limits := database.Pool.TurnLimits()
	limits.Wait = 200 * time.Millisecond
	database.Pool.SetTurnLimitsForTest(limits)
	failure := map[string]any{"kind": "start_failed", "role": "implementer", "cause": "launch_refused", "launch": 1, "at": "2026-12-01T10:00:00Z"}

	hold := apitest.HoldIssueElsewhere(t, database, issue)
	refused := sendRoleFailure(t, handler, issue, nil, failure)
	if code := apitest.RefusalCode(refused.Body.Bytes()); refused.Code != http.StatusTooManyRequests || code != "EDIT_QUEUE_FULL" {
		t.Errorf("a failure of a held issue answered %d %s, want 429 EDIT_QUEUE_FULL", refused.Code, refused.Body.String())
	}
	hold.Release()
	if failures := roleFailedEvents(t, handler, issue); len(failures) != 0 {
		t.Errorf("the refused failure is recorded: %+v", failures)
	}
	recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, failure), http.StatusCreated, "the failure sent again once the issue is free")
}

// The daemon sends a failure again after a lost answer or a restart. A failure of a role, task,
// launch and kind that the issue already holds appends nothing and answers 200 with the event that
// holds it, as stored, whatever cause, detail, session or time the repeat names. The same launch
// of another kind is another failure.
func TestARepeatedAgentFailureAnswersTheEventItRecorded(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	failure := map[string]any{
		"kind": "start_failed", "role": "reviewer", "task": "check-the-reader", "cause": "never_registered",
		"launch": 4, "at": "2026-12-01T10:00:00Z",
	}

	first := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, failure), http.StatusCreated, "the first record")
	events := issueEventCount(t, database, issue)
	repeat := maps.Clone(failure)
	repeat["cause"], repeat["detail"], repeat["session"], repeat["at"] = "launch_refused", "a later reading", "ses-reviewer", "2026-12-01T10:05:00Z"
	again := sendRoleFailure(t, handler, issue, nil, repeat)
	answered := recordedRoleFailure(t, again, http.StatusOK, "the repeat of the record")
	if answered.Issue != first.Issue || answered.EventID != first.EventID || answered.Seq != first.Seq ||
		!answered.CreatedAt.Equal(first.CreatedAt) || !sameRoleFailure(answered.Failure, first.Failure) {
		t.Errorf("the repeat answered %+v, want the first record's event %+v", answered, first)
	}
	if after := issueEventCount(t, database, issue); after != events {
		t.Errorf("%s holds %d events after the repeat, want the %d it held before it", issue, after, events)
	}
	if failures := roleFailedEvents(t, handler, issue); len(failures) != 1 || failures[0].ID != first.EventID || failures[0].Payload.Cause != "never_registered" {
		t.Errorf("the events of %s hold %+v after a record and its repeat, want event %d with its first cause", issue, failures, first.EventID)
	}

	other := maps.Clone(failure)
	other["kind"] = "process_lost"
	lost := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, other), http.StatusCreated, "a process_lost of the same launch")
	if lost.EventID == first.EventID {
		t.Errorf("the process_lost of launch 4 answered the start_failed's event %d, want an event of its own", first.EventID)
	}
	if failures := roleFailedEvents(t, handler, issue); len(failures) != 2 {
		t.Errorf("the events of %s hold %d issue.role_failed events after two kinds of one launch, want 2", issue, len(failures))
	}
}

// Only the issue's daemon records an agent failure. A role's session, another project's daemon and
// a person are each refused 403 STEP_WRITER, and the issue holds no event of it.
func TestOnlyTheIssuesDaemonRecordsAnAgentFailure(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	failure := map[string]any{"kind": "process_lost", "role": "implementer", "cause": "died", "launch": 1, "at": "2026-12-01T10:00:00Z"}
	events := issueEventCount(t, database, issue)

	body := map[string]any{"actor": apitest.DaemonSessionOf("ACME")}
	maps.Copy(body, failure)
	for _, refused := range []struct {
		who      string
		response *httptest.ResponseRecorder
	}{
		{"a role's session", sendRoleFailure(t, handler, issue, map[string]any{"kind": "session", "id": "ses-implementer"}, failure)},
		{"another project's daemon", sendRoleFailure(t, handler, issue, apitest.DaemonSessionOf("OTHER"), failure)},
		{"a person", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/role-failures", body, "alice")},
	} {
		if code, text := testserver.RefusalOf(t, refused.response); refused.response.Code != http.StatusForbidden || code != "STEP_WRITER" {
			t.Errorf("the record of %s answered %d %s %q, want 403 STEP_WRITER", refused.who, refused.response.Code, code, text)
		}
	}
	if after := issueEventCount(t, database, issue); after != events {
		t.Errorf("%s holds %d events after three refused records, want the %d it held before them", issue, after, events)
	}
	if failures := roleFailedEvents(t, handler, issue); len(failures) != 0 {
		t.Errorf("the events of %s hold %+v after three refused records, want none", issue, failures)
	}
}

func selectRoleFailurePlan(t *testing.T, rig testserver.TaskWorkflowRig) *workflowstore.TaskWorkflow {
	t.Helper()
	const text = ":::plan_task{#work}\nBuild the first change.\n:::\n\n" +
		":::plan_task{#more}\nBuild the second change.\n:::\n"
	plan := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", text)
	testserver.AwaitSettled(t, rig.Database, plan.ID)
	apitest.WantStatus(t, "select authored tasks that merge separately",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1,
			"tasks": []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				{"id": "more", "role": "implementer", "merges": true},
			},
		}), http.StatusOK)
	// The workflow response does not list untaken generated slots that are not ready.
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil {
		t.Fatalf("read persisted slots for %s: %v", rig.Issue.Key, err)
	}
	return workflow
}

func TestAgentFailuresKeepWorkflowSlotKeys(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	workflow := selectRoleFailurePlan(t, rig)
	work := apitest.TaskSlotIn(t, *workflow, "work")
	more := apitest.TaskSlotIn(t, *workflow, "more")
	retro := workflow.Slot("generated/retro/1/" + work.Key)
	if work.Key != issue+"/plan-md#work@1" || more.Key != issue+"/plan-md#more@1" || retro == nil {
		t.Fatalf("the selected plan did not persist the two authored slots and the generated retro: %q, %q, %+v", work.Key, more.Key, retro)
	}

	other := rig
	other.Issue = rig.RouteTour.Issue(t)
	other.Daemon = testserver.OutageByItsDaemon(t, rig.RouteTour, core.LegionProjectOfForTest(other.Issue.Key), nil).As
	foreign := apitest.TaskSlotIn(t, *selectRoleFailurePlan(t, other), "work")

	const route = "/role-failures"
	body := func(task, role, kind string) map[string]any {
		failure := map[string]any{
			"actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue)),
			"kind":  kind, "role": role, "cause": "provider_error", "launch": 1, "at": "2026-12-01T10:00:00Z",
		}
		if task != "" {
			failure["task"] = task
		}
		return failure
	}
	t.Run("refused records append no events", func(t *testing.T) {
		worker := rig.Worker(t, "session-without-daemon-authority")
		for _, tc := range []struct {
			name, key string
			caller    testserver.TourCaller
			status    int
			code      string
		}{
			{"malformed key", work.Key + "/extra", rig.Daemon, http.StatusBadRequest, "INVALID_BODY"},
			{"unknown generated slot", "generated/retro/2/" + work.Key, rig.Daemon, http.StatusBadRequest, "INVALID_BODY"},
			{"another issue's real slot", foreign.Key, rig.Daemon, http.StatusBadRequest, "INVALID_BODY"},
			{"no credential", work.Key, testserver.TourCaller{}, http.StatusUnauthorized, "NO_IDENTITY"},
			{"another project's daemon", work.Key, other.Daemon, http.StatusForbidden, "PROJECT_SCOPE"},
			{"worker claiming to be the daemon", work.Key, worker, http.StatusForbidden, "ACTOR_SESSION_MISMATCH"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := issueEventCount(t, rig.Database, issue)
				answer := rig.Call(t, http.MethodPost, route, tc.caller, body(tc.key, "implementer", "start_failed"))
				if after := issueEventCount(t, rig.Database, issue); after != before {
					t.Errorf("refused write of %q changed the issue event count from %d to %d", tc.key, before, after)
				}
				apitest.RequireRefused(t, answer, tc.status, tc.code)
			})
		}
	})

	t.Run("authored and generated keys name distinct records", func(t *testing.T) {
		requests := []map[string]any{
			body(work.Key, "implementer", "start_failed"),
			body(more.Key, "implementer", "start_failed"),
			body(retro.Key, "retro", "process_lost"),
		}
		var recorded []roleFailureAnswer
		for _, sent := range requests {
			before := issueEventCount(t, rig.Database, issue)
			answer := rig.Call(t, http.MethodPost, route, rig.Daemon, sent)
			if answer.Code != http.StatusCreated {
				t.Errorf("record workflow slot %q: status=%d body=%s; issue event count %d -> %d, want 201",
					sent["task"], answer.Code, answer.Body.String(), before, issueEventCount(t, rig.Database, issue))
				continue
			}
			got := apitest.DecodeBody[roleFailureAnswer](t, answer)
			if got.Issue != issue || got.Failure.Task != sent["task"] {
				t.Errorf("record of %q returned issue %s and task %q; want issue %s and the full key", sent["task"], got.Issue, got.Failure.Task, issue)
			}
			recorded = append(recorded, got)
		}
		if len(recorded) != len(requests) {
			return
		}
		if recorded[0].EventID == recorded[1].EventID {
			t.Errorf("two authored slots with the same role, kind and launch share event %d", recorded[0].EventID)
		}

		before := issueEventCount(t, rig.Database, issue)
		retry := maps.Clone(requests[0])
		retry["cause"], retry["at"] = "never_registered", "2026-12-01T10:05:00Z"
		first := recorded[0]
		again := recordedRoleFailure(t, rig.Call(t, http.MethodPost, route, rig.Daemon, retry), http.StatusOK, "retry under the same workflow slot")
		if again.Issue != first.Issue || again.EventID != first.EventID || again.Seq != first.Seq ||
			!again.CreatedAt.Equal(first.CreatedAt) || !sameRoleFailure(again.Failure, first.Failure) {
			t.Errorf("retry answered %+v, want the original event %+v", again, first)
		}
		if after := issueEventCount(t, rig.Database, issue); after != before {
			t.Errorf("retry changed the issue event count from %d to %d", before, after)
		}
		failures := roleFailedEvents(t, rig.Handler, issue)
		if len(failures) != len(requests) {
			t.Fatalf("read %d failure events, want %d: %+v", len(failures), len(requests), failures)
		}
		for i, event := range failures {
			if event.ID != recorded[i].EventID || event.Payload.Task != requests[i]["task"] || !sameRoleFailure(event.Payload, recorded[i].Failure) {
				t.Errorf("stored event %d holds %+v, want event %d for task %q without any change on retry", event.ID, event.Payload, recorded[i].EventID, requests[i]["task"])
			}
		}
	})

	t.Run("task is still optional", func(t *testing.T) {
		answer := recordedRoleFailure(t, rig.Call(t, http.MethodPost, route, rig.Daemon, body("", "implementer", "start_failed")),
			http.StatusCreated, "record without a task after a workflow has been selected")
		for _, event := range roleFailedEvents(t, rig.Handler, issue) {
			if event.ID == answer.EventID {
				if _, set := event.Members["task"]; set {
					t.Errorf("event %d holds a task although the daemon omitted it", event.ID)
				}
				return
			}
		}
		t.Errorf("the issue holds no record of the failure without a task: event %d", answer.EventID)
	})

	t.Run("delayed record after an ordinary close", func(t *testing.T) {
		if closed := apitest.ChangeIssue(t, other.Handler, other.Issue.Key, map[string]any{"status": "done"}, "alice"); closed.Status != "done" {
			t.Fatalf("ordinary close returned %q, want done", closed.Status)
		}
		late := body(foreign.Key, "implementer", "start_failed")
		late["actor"] = apitest.DaemonSessionOf(core.LegionProjectOfForTest(other.Issue.Key))
		answer := recordedRoleFailure(t, other.Call(t, http.MethodPost, route, other.Daemon, late), http.StatusCreated, "record for a persisted slot after close")
		if failures := roleFailedEvents(t, other.Handler, other.Issue.Key); len(failures) != 1 ||
			failures[0].ID != answer.EventID || failures[0].Payload.Task != foreign.Key {
			t.Errorf("the closed issue holds %+v, want one failure for %q", failures, foreign.Key)
		}
	})
}

func taskFailureBody(issue, task, binding string) map[string]any {
	body := map[string]any{
		"actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue)),
		"kind":  "process_lost", "role": "implementer", "task": task,
		"cause": "died", "launch": 1, "at": "2026-12-31T10:00:00Z",
	}
	if binding != "" {
		body["task_binding"] = binding
	}
	return body
}

func TestLocalTaskFailureBindingDistinguishesSuccessorClaims(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	const task = "default/work"
	team := uuid.NewString()
	first := rig.Take(t, "work", team)
	binding := rig.Confirm(t, first, team, rig.Worker(t, "session-failed-first"))
	a := taskFailureBody(rig.Issue.Key, task, binding)
	firstEvent := recordedRoleFailure(t, rig.Call(t, http.MethodPost, "/role-failures", rig.Daemon, a), http.StatusCreated, "record the first attempt's process loss")
	closed := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "close the first task attempt",
		rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon, map[string]any{"team_run": team, "attempt": first}), http.StatusOK))
	apitest.WantStatus(t, "reopen the slot after proof of the first launch's end",
		rig.Call(t, http.MethodPost, "/tasks/work/release/open", rig.Daemon, map[string]any{
			"team_run": team, "release_id": closed.ID,
			"ended": []map[string]any{{"attempt": first, "number": 1, "binding_id": binding}},
		}), http.StatusOK)
	next := rig.Take(t, "work", team)
	if next == first {
		t.Fatal("release did not create a successor attempt")
	}
	b := taskFailureBody(rig.Issue.Key, task, rig.Confirm(t, next, team, rig.Worker(t, "session-failed-second")))
	secondEvent := recordedRoleFailure(t, rig.Call(t, http.MethodPost, "/role-failures", rig.Daemon, b), http.StatusCreated, "record the successor attempt's process loss at the same claim generation")
	if firstEvent.EventID == secondEvent.EventID {
		t.Fatal("distinct local bindings at one claim generation returned the same event")
	}
	for i, request := range []map[string]any{a, b} {
		want := []roleFailureAnswer{firstEvent, secondEvent}[i]
		got := recordedRoleFailure(t, rig.Call(t, http.MethodPost, "/role-failures", rig.Daemon, request), http.StatusOK, "replay the exact historical launch")
		if got.EventID != want.EventID || got.Seq != want.Seq || !got.CreatedAt.Equal(want.CreatedAt) ||
			got.Failure.Task != task || !sameRoleFailure(got.Failure, want.Failure) {
			t.Fatalf("retry got event %d with task %q; want the original receipt %d with %q", got.EventID, got.Failure.Task, want.EventID, task)
		}
	}
	if events := roleFailedEvents(t, rig.Handler, rig.Issue.Key); len(events) != 2 {
		t.Fatalf("two local failures after replay yielded %d events, want 2", len(events))
	}
}

func TestOutsideTaskFailuresSeparateTheirSourcesWithoutDisclosingThem(t *testing.T) {
	t.Parallel()
	source, taker, team, take := testserver.ManualOutsideTask(t)
	dest := taker.Issue.Key
	other, _ := testserver.ActiveTaskTeam(t, source.RouteTour)
	confirm := func(source testserver.TaskWorkflowRig, attempt, worker string) string {
		t.Helper()
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the source task under the taking team",
			source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", taker.Daemon, map[string]any{
				"team_run": team, "session": taker.Worker(t, worker).Token, "binding_id": binding,
				"readiness_revision": source.LaunchRevision(t, attempt),
			}), http.StatusOK)
		return binding
	}
	const task = "default/work"
	first := confirm(source, take(), "session-outside-loss-first")
	bound := taskFailureBody(dest, task, first)
	bound["detail"] = "The source " + source.Issue.Key + " has confidential task text."
	legacy := maps.Clone(bound)
	delete(legacy, "task_binding")
	post := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return taker.Call(t, http.MethodPost, "/role-failures", taker.Daemon, body)
	}
	a := recordedRoleFailure(t, post(bound), http.StatusCreated, "record the first outside launch")
	legacyReceipt := recordedRoleFailure(t, post(legacy), http.StatusOK, "recover the only possible launch for an older sender")
	if legacyReceipt.EventID != a.EventID || !sameRoleFailure(legacyReceipt.Failure, a.Failure) {
		t.Fatalf("the unique legacy match returned event %d, want the original event %d", legacyReceipt.EventID, a.EventID)
	}

	secondSource := source
	secondSource.Issue = source.RouteTour.Issue(t)
	secondSource.Daemon = testserver.OutageByItsDaemon(t, source.RouteTour, core.LegionProjectOfForTest(secondSource.Issue.Key), nil).As
	secondSource.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(secondSource.Issue.Key), "acme/source")
	apitest.SetIssueStatus(t, source.Handler, secondSource.Issue.Key, "backlog")
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take an independent source's slot of the same name",
		secondSource.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon,
			apitest.OutsideTaskTakeBody(dest, team, secondSource.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	second := confirm(secondSource, grant.Attempt, "session-outside-loss-second")
	apitest.RequireRefused(t, post(legacy), http.StatusConflict, "RUN_REPORT_CONFLICT")
	wrongTeam := taskFailureBody(other.Issue.Key, task, first)
	apitest.RequireRefused(t, other.Call(t, http.MethodPost, "/role-failures", other.Daemon, wrongTeam), http.StatusBadRequest, "INVALID_BODY")
	sameProject := taker
	sameProject.Issue.Key = apitest.CreateIssue(t, taker.Handler, map[string]any{
		"project": core.LegionProjectOfForTest(dest), "title": "A different issue on the executing project",
	}, "alice").Key
	apitest.RequireRefused(t, sameProject.Call(t, http.MethodPost, "/role-failures", taker.Daemon,
		taskFailureBody(sameProject.Issue.Key, task, first)), http.StatusBadRequest, "INVALID_BODY")
	unknown := taskFailureBody(dest, task, uuid.NewString())
	apitest.RequireRefused(t, post(unknown), http.StatusBadRequest, "INVALID_BODY")
	alienTask := taskFailureBody(dest, "default/unrelated", first)
	apitest.RequireRefused(t, post(alienTask), http.StatusBadRequest, "INVALID_BODY")

	b := recordedRoleFailure(t, post(taskFailureBody(dest, task, second)), http.StatusCreated, "record the other source's first loss")
	if a.EventID == b.EventID {
		t.Fatal("failures on separate source tasks collapsed")
	}
	for _, origin := range []testserver.TaskWorkflowRig{source, secondSource} {
		testserver.MakeProjectPrivate(t, origin.Database, *api.ServerDepsForTest(origin.Served), core.LegionProjectOfForTest(origin.Issue.Key))
	}
	for i, binding := range []string{first, second} {
		want := []roleFailureAnswer{a, b}[i]
		body := taskFailureBody(dest, task, binding)
		body["detail"] = legacy["detail"]
		got := recordedRoleFailure(t, post(body), http.StatusOK, "replay the exact outside launch")
		if got.EventID != want.EventID || got.Seq != want.Seq || !got.CreatedAt.Equal(want.CreatedAt) ||
			!sameRoleFailure(got.Failure, want.Failure) || got.Failure.Task != "urn:uuid:"+binding || got.Failure.Detail != "" {
			t.Fatalf("outside retry returned %+v, want original event %d with just the binding", got, want.EventID)
		}
	}

	reader := taker.Worker(t, "session-failure-destination-reader")
	for _, origin := range []testserver.TaskWorkflowRig{source, secondSource} {
		if got := origin.Call(t, http.MethodGet, "/events", reader, nil); got.Code == http.StatusOK {
			t.Fatalf("the destination reader can read a source issue: %s", got.Body.String())
		}
	}
	view := apitest.DecodeBody[core.Page[core.ScopedEvent]](t, apitest.WantStatus(t, "read the destination issue only",
		taker.Call(t, http.MethodGet, "/events", reader, nil), http.StatusOK))
	wantTasks := map[int64]string{a.EventID: "urn:uuid:" + first, b.EventID: "urn:uuid:" + second}
	for _, event := range view.Items {
		if event.Type != model.IssueRoleFailedEventType {
			continue
		}
		payload, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatal(err)
		}
		var failure model.IssueRoleFailedEventPayload
		if err := json.Unmarshal(payload, &failure); err != nil {
			t.Fatal(err)
		}
		if want := wantTasks[event.ID]; want == "" || failure.Task != want || failure.Key != dest || failure.Detail != "" ||
			strings.Contains(string(payload), source.Issue.Key) || strings.Contains(string(payload), secondSource.Issue.Key) ||
			strings.Contains(string(payload), task) || strings.Contains(string(payload), "confidential task text") ||
			strings.Contains(string(payload), `"task_binding"`) {
			t.Fatalf("the destination event %d did not expose just its expected launch: %s", event.ID, payload)
		}
		delete(wantTasks, event.ID)
	}
	if len(wantTasks) != 0 {
		t.Fatalf("the destination reader did not see the original failure events: %v", wantTasks)
	}
}

// An agent failure notifies nobody. The issue is routed to a session, which a notifying event of
// the issue reaches. The failure's event is handed to Envoy on the issue's own topic alone, and
// each copy is quiet, so no listener wakes a session for it; no copy reaches the routed session,
// and the issue's person finds no Inbox row of the issue.
func TestAnAgentFailureNotifiesNobody(t *testing.T) {
	t.Parallel()
	published := &apitest.RecordingOutboxPublisher{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Relay: true, OutboxPublisher: published})
	issue := testserver.RoleHolderIssue(t, handler)
	const routed = "ses-routed"
	apitest.RequireTaken(t, "route "+issue+" to "+routed, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"route": "session:" + routed}, "alice"), http.StatusOK)
	inboxRows := func(when string) int {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read alice's Inbox %s: status=%d body=%s", when, response.Code, response.Body.String())
		}
		rows := 0
		for _, row := range apitest.DecodeBody[[]struct {
			Issue *struct {
				Key string `json:"key"`
			} `json:"issue"`
		}](t, response) {
			if row.Issue != nil && row.Issue.Key == issue {
				rows++
			}
		}
		return rows
	}
	before := inboxRows("before the failure")

	recorded := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, map[string]any{
		"kind": "process_lost", "role": "implementer", "session": "ses-implementer", "cause": "died", "launch": 3,
		"at": "2026-12-01T10:00:00Z",
	}), http.StatusCreated, "the record of a lost agent")
	testwait.Until(t, "the outbox to hand on event "+strconv.FormatInt(recorded.EventID, 10), func() (bool, bool) {
		var done bool
		if err := database.Pool.QueryRow(t.Context(), `select published_at is not null from event_delivery where id = $1`, recorded.EventID).Scan(&done); err != nil {
			t.Fatalf("read the publication of event %d: %v", recorded.EventID, err)
		}
		return done, done
	})

	copies := published.QuietOf(t, recorded.EventID)
	if len(copies) == 0 {
		t.Fatalf("the outbox handed on no copy of event %d", recorded.EventID)
	}
	for topic, quiet := range copies {
		if !quiet {
			t.Errorf("the copy of event %d on %s is not quiet: a listener wakes its subscribers for it", recorded.EventID, topic)
		}
		if strings.HasPrefix(topic, "notifications.agent.") || topic == contracts.LegacyAgentSubject(routed) {
			t.Errorf("a copy of event %d went to the session topic %s, want none", recorded.EventID, topic)
		}
	}
	if failures := roleFailedEvents(t, handler, issue); len(failures) != 1 || failures[0].Notify {
		t.Errorf("the events of %s hold %+v, want one issue.role_failed that notifies nobody", issue, failures)
	}
	if after := inboxRows("after the failure"); after != before {
		t.Errorf("alice's Inbox holds %d rows of %s after the failure, want the %d it held before it", after, issue, before)
	}
}
