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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func TestAWorkflowLaunchCanHaveBothFailureKindsWithoutClaimingLegacyReceipts(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	const occurrence = "f12112ea-d5d9-46fc-a0a4-37d1368f9ace"
	for _, kind := range []string{"start_failed", "process_lost"} {
		failure := map[string]any{
			"kind": kind, "role": "implementer", "task": "wire-reader", "cause": "provider_error",
			"launch": 2, "at": "2026-12-01T10:00:00Z",
		}
		keyed := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, failure), http.StatusCreated, kind)
		if _, err := database.Pool.Exec(t.Context(), `insert into issue_role_failure_occurrences (event_id, issue_key, occurrence_id)
			values ($1, $2, $3)`, keyed.EventID, issue, occurrence); err != nil {
			t.Fatalf("one workflow launch must hold both failure kinds: attaching %s: %v", kind, err)
		}
		failure["session"] = "legacy-worker"
		legacy := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, failure), http.StatusCreated, "the keyless "+kind)
		if legacy.EventID == keyed.EventID || legacy.Failure.Session != "legacy-worker" {
			t.Fatalf("the keyless %s did not get its own receipt: %+v", kind, legacy)
		}
		replay := recordedRoleFailure(t, sendRoleFailure(t, handler, issue, nil, failure), http.StatusOK, "replay the keyless "+kind)
		if replay.EventID != legacy.EventID || !sameRoleFailure(replay.Failure, legacy.Failure) {
			t.Fatalf("replaying %s got %+v, want %+v", kind, replay, legacy)
		}
	}
}

func TestTheCompatibilityReceiverRefusesWorkflowBindings(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	for _, sample := range []struct {
		task, member string
		binding      any
	}{
		{"wire-reader", "task_binding", "f12112ea-d5d9-46fc-a0a4-37d1368f9ace"},
		{issue + "/plan-md#work@1", "task_binding", "f12112ea-d5d9-46fc-a0a4-37d1368f9ace"},
		{"wire-reader", "TASK_BINDING", nil},
	} {
		failure := map[string]any{
			"kind": "process_lost", "role": "implementer", "task": sample.task, "cause": "died",
			"launch": 2, "at": "2026-12-01T10:00:00Z", sample.member: sample.binding,
		}
		response := sendRoleFailure(t, handler, issue, nil, failure)
		if response.Code != http.StatusBadRequest || apitest.RefusalCode(response.Body.Bytes()) != "INVALID_BODY" ||
			!strings.Contains(response.Body.String(), "this Dispatch receiver does not accept task_binding.") {
			t.Errorf("a workflow binding for %q gave status %d, want 400 INVALID_BODY: %s", sample.task, response.Code, response.Body)
		}
	}
	if failures := roleFailedEvents(t, handler, issue); len(failures) != 0 {
		t.Fatalf("rejected workflow bindings recorded %d events: %+v", len(failures), failures)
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
