package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The step records of an issue. The Legion daemon writes each run of each step twice, at its
// start and at its end, under one id (PUT /api/v1/issues/{key}/steps/{id}), and a person reads
// every run of the issue (GET /api/v1/issues/{key}/steps). The rows below drive both routes over
// the credentials a daemon and a person present, and never over the store itself.

// The start and the end of the runs the rows below write.
var (
	stepStart = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	stepEnd   = stepStart.Add(25 * time.Minute)
)

// stepIdentity is what every write of the implementing step of an issue's first run names, its
// start's and its end's alike: the task, the place, the kind, the role, the type and the run.
func stepIdentity(actor map[string]any) map[string]any {
	return map[string]any{
		"actor": actor, "task": "default", "step": 2, "kind": "step", "role": "implementer",
		"type": "implementation", "generation": 1,
	}
}

// implementerStart is the start of that step as the daemon writes it: the identity, the agent
// and the moment the role was entered.
func implementerStart(actor map[string]any) map[string]any {
	body := stepIdentity(actor)
	body["agent"] = "legion-leg-leg-1-implementer"
	body["started_at"] = stepStart
	return body
}

// implementerEnd is that step's end: the identity, how the run ended and when, and the model that
// answered it.
func implementerEnd(actor map[string]any, result string, at time.Time) map[string]any {
	body := stepIdentity(actor)
	body["result"] = result
	body["ended_at"] = at
	body["model"] = "anthropic/claude-opus-5"
	return body
}

// withFields is body with the fields of more set over it, and body itself unchanged: a step's, a
// rating's or a plan's.
func withFields(body map[string]any, more map[string]any) map[string]any {
	merged := maps.Clone(body)
	maps.Copy(merged, more)
	return merged
}

func putStep(t *testing.T, handler *daemonStepHandler, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return daemonStepRequest(t, handler, "/api/v1/issues/"+issue+"/steps/"+id, body)
}

// putStepOK is putStep for a write the row expects to land, answering the record it answered.
func putStepOK(t *testing.T, handler *daemonStepHandler, issue, id string, body any) model.StepRecord {
	t.Helper()
	response := putStep(t, handler, issue, id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("write step %s of %s: status=%d body=%s, want 200", id, issue, response.Code, response.Body.String())
	}
	return decodeBody[model.StepRecord](t, response)
}

// readSteps reads the steps of issue as a person reads them.
func readSteps(t *testing.T, handler http.Handler, issue string) model.IssueSteps {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the steps of %s: status=%d body=%s, want 200", issue, response.Code, response.Body.String())
	}
	return decodeBody[model.IssueSteps](t, response)
}

// stepsOf is every record the read of issue lists, task after task.
func stepsOf(t *testing.T, handler http.Handler, issue string) []model.StepRecord {
	t.Helper()
	var steps []model.StepRecord
	for _, task := range readSteps(t, handler, issue).Tasks {
		steps = append(steps, task.Steps...)
	}
	return steps
}

// stepOf is the run id as the read of issue lists it; a read that does not list it fails the test.
func stepOf(t *testing.T, handler http.Handler, issue, id string) model.StepRecord {
	t.Helper()
	steps := stepsOf(t, handler, issue)
	index := slices.IndexFunc(steps, func(step model.StepRecord) bool { return step.ID == id })
	if index < 0 {
		t.Fatalf("the read of %s does not list the run %s", issue, id)
	}
	return steps[index]
}

// A start and then an end of one run, as the daemon writes them, read back by a person: one task,
// one record holding the start's fields and the end's, and its attempt. The end's answer is the
// record as the read lists it.
func TestTheDaemonWritesAStepAndAReaderReadsIt(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	id := uuid.NewString()

	started := putStepOK(t, handler, issue, id, implementerStart(daemonSessionOf("LEG")))
	if started.StartedAt == nil || !started.StartedAt.Equal(stepStart) || started.Result != "" || started.EndedAt != nil {
		t.Fatalf("the start's answer is %s, want the run started at %s and not ended", asJSON(t, started), stepStart)
	}
	ended := putStepOK(t, handler, issue, id, implementerEnd(daemonSessionOf("LEG"), "passed", stepEnd))

	read := readSteps(t, handler, issue)
	if read.Issue != issue || len(read.Tasks) != 1 || read.Tasks[0].Task != "default" || len(read.Tasks[0].Steps) != 1 {
		t.Fatalf("the read of %s is %+v, want the one task default with one step", issue, read)
	}
	want := model.StepRecord{
		ID: id, Issue: issue, Task: "default", Step: 2, Kind: "step", Role: "implementer",
		Type: "implementation", Agent: "legion-leg-leg-1-implementer", Model: "anthropic/claude-opus-5",
		Generation: 1, Attempt: 1, StartedAt: &stepStart, EndedAt: &stepEnd, Result: "passed",
	}
	if got := asJSON(t, read.Tasks[0].Steps[0]); got != asJSON(t, want) {
		t.Fatalf("the read lists\n%s\nwant\n%s", got, asJSON(t, want))
	}
	if got := asJSON(t, ended); got != asJSON(t, want) {
		t.Fatalf("the end's answer is\n%s\nwant the record as the read lists it\n%s", got, asJSON(t, want))
	}
	// A record whose run never reported answers no report and no step it returned to, as null.
	raw := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice").Body.String()
	for _, absent := range []string{`"returned_to":null`, `"report":null`} {
		if !strings.Contains(raw, absent) {
			t.Fatalf("the read %s does not carry %s", raw, absent)
		}
	}
}

// A run's session, its report and its generation reach the store from the body and come back from
// it as written. The start names no session, as the daemon's start does, and the end names the
// session with the model, as one pair; a later end that names another session leaves it. The
// write's answers and the read carry that pair, the report in its canonical spelling and
// generation 2, beside its attempt 1 and the place it returned to.
func TestARunsSessionReportAndGenerationComeBackAsWritten(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	id, report := uuid.NewString(), uuid.NewString()
	identity := withFields(stepIdentity(daemonSessionOf("LEG")), map[string]any{"generation": 2})
	started := putStepOK(t, handler, issue, id, withFields(identity, map[string]any{
		"agent": "legion-leg-leg-1-implementer", "started_at": stepStart,
	}))
	if started.Session != "" || started.Model != "" {
		t.Fatalf("the start answers %s, want no session and no model yet", asJSON(t, started))
	}
	ended := putStepOK(t, handler, issue, id, withFields(identity, map[string]any{
		"result": "failed", "ended_at": stepEnd, "model": "anthropic/claude-opus-5",
		"session": "ses_implementer_run", "report": strings.ToUpper(report), "returned_to": 1,
	}))

	returned := 1
	want := model.StepRecord{
		ID: id, Issue: issue, Task: "default", Step: 2, Kind: "step", Role: "implementer",
		Type: "implementation", Agent: "legion-leg-leg-1-implementer", Session: "ses_implementer_run",
		Model: "anthropic/claude-opus-5", Generation: 2, Attempt: 1, StartedAt: &stepStart,
		EndedAt: &stepEnd, Result: "failed", ReturnedTo: &returned, Report: &report,
	}
	if got := asJSON(t, ended); got != asJSON(t, want) {
		t.Fatalf("the end's answer is\n%s\nwant\n%s", got, asJSON(t, want))
	}
	again := putStepOK(t, handler, issue, id, withFields(identity, map[string]any{
		"result": "failed", "ended_at": stepEnd, "session": "ses_a_later_session",
	}))
	if got := asJSON(t, again); got != asJSON(t, want) {
		t.Fatalf("the repeated end's answer is\n%s\nwant the first end's session\n%s", got, asJSON(t, want))
	}
	if steps := stepsOf(t, handler, issue); len(steps) != 1 || asJSON(t, steps[0]) != asJSON(t, want) {
		t.Fatalf("the read lists %+v, want the one record\n%s", steps, asJSON(t, want))
	}
}

// A second run of one step answers attempt 2, on its start and on its end, and the end's answer is
// the record as the read lists it; the first run still reads attempt 1.
func TestASecondRunOfAStepAnswersAttemptTwo(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	daemon := daemonSessionOf("LEG")
	first, second := uuid.NewString(), uuid.NewString()
	putStepOK(t, handler, issue, first, implementerStart(daemon))
	putStepOK(t, handler, issue, first, implementerEnd(daemon, "stopped", stepEnd))

	againStart, againEnd := stepEnd.Add(time.Minute), stepEnd.Add(time.Hour)
	started := putStepOK(t, handler, issue, second, withFields(implementerStart(daemon), map[string]any{"started_at": againStart}))
	if started.Attempt != 2 || started.Generation != 1 {
		t.Fatalf("the second run's start answers %s, want attempt 2 of generation 1", asJSON(t, started))
	}
	ended := putStepOK(t, handler, issue, second, implementerEnd(daemon, "passed", againEnd))
	want := model.StepRecord{
		ID: second, Issue: issue, Task: "default", Step: 2, Kind: "step", Role: "implementer",
		Type: "implementation", Agent: "legion-leg-leg-1-implementer", Model: "anthropic/claude-opus-5",
		Generation: 1, Attempt: 2, StartedAt: &againStart, EndedAt: &againEnd, Result: "passed",
	}
	if got := asJSON(t, ended); got != asJSON(t, want) {
		t.Fatalf("the second run's end answers\n%s\nwant\n%s", got, asJSON(t, want))
	}
	steps := stepsOf(t, handler, issue)
	if len(steps) != 2 || steps[0].ID != first || steps[0].Attempt != 1 || asJSON(t, steps[1]) != asJSON(t, want) {
		t.Fatalf("the read lists %+v, want the first run at attempt 1 and then\n%s", steps, asJSON(t, want))
	}
}

// The read answers each task once, in the order of its first step, with its steps in the order
// they ran.
func TestTheReadListsTasksInTheOrderOfTheirFirstStep(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	daemon := daemonSessionOf("LEG")
	run := func(task string, place int, at time.Time) string {
		id := uuid.NewString()
		putStepOK(t, handler, issue, id, map[string]any{
			"actor": daemon, "task": task, "step": place, "kind": "step", "role": "implementer",
			"type": "implementation", "generation": 1, "started_at": at,
		})
		return id
	}
	firstDocs := run("docs", 1, stepStart)
	code := run("default", 1, stepStart.Add(time.Minute))
	secondDocs := run("docs", 2, stepStart.Add(2*time.Minute))

	read := readSteps(t, handler, issue)
	var got []string
	for _, task := range read.Tasks {
		for _, step := range task.Steps {
			got = append(got, task.Task+"/"+step.ID)
		}
	}
	want := []string{"docs/" + firstDocs, "docs/" + secondDocs, "default/" + code}
	if !slices.Equal(got, want) {
		t.Fatalf("the read lists %v, want %v", got, want)
	}
}

// A person or an unproven credential naming the wrong session cannot write a daemon step.
func TestAWriteThatNamesAnotherSessionIsRefused(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	path := "/api/v1/issues/" + issue + "/steps/"

	person := dispatchRequest(t, handler, http.MethodPut, path+uuid.NewString(), implementerStart(nil), "alice")
	expectRefusal(t, "a person's write", person, http.StatusForbidden, contracts.StepWriterCode, "legion-daemon:LEG", issue)
	for _, session := range []string{legionDaemonSessionPrefix + "OTHER", "ses_agent"} {
		refused := sessionRequest(t, handler, http.MethodPut, path+uuid.NewString(), implementerStart(map[string]any{"kind": "session", "id": session}))
		expectRefusal(t, "a write as "+session, refused, http.StatusForbidden, contracts.StepWriterCode, "legion-daemon:LEG", issue)
	}
	if steps := stepsOf(t, handler, issue); len(steps) != 0 {
		t.Fatalf("the refused writes left %d records, want none", len(steps))
	}

	id := uuid.NewString()
	putStepOK(t, handler, issue, id, implementerStart(daemonSessionOf("LEG")))
	if steps := stepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != id {
		t.Fatalf("the daemon's write left %+v, want the one record %s", steps, id)
	}
}

// A closed issue takes the record of the merge that closed it, where a handoff, which a running
// role writes, is refused there.
func TestAClosedIssueTakesItsMergeRecord(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	closeIssue(t, handler, issue)

	assertRefusedOnClosedIssue(t, "a handoff", postHandoff(t, handler, issue, "implement", `{}`))
	id := uuid.NewString()
	merged := putStepOK(t, handler, issue, id, map[string]any{
		"actor": daemonSessionOf("LEG"), "task": "default", "step": 0, "kind": "merge", "role": "merger",
		"generation": 1, "result": "passed", "ended_at": stepEnd,
	})
	if merged.Kind != "merge" || merged.Step != 0 || merged.Agent != "" || merged.Result != "passed" || merged.Attempt != 1 {
		t.Fatalf("the merge record is %s, want a merge at step 0 with no agent, passed, attempt 1", asJSON(t, merged))
	}
	if steps := stepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != id {
		t.Fatalf("the closed issue's read lists %+v, want its merge record", steps)
	}
}

// A write to an issue Dispatch does not hold is 404 ISSUE_NOT_FOUND, a code of its own, which the
// daemon tells from the 404 of a Dispatch that does not serve the route: that answer carries no
// such code.
func TestAnUnknownIssueIsIssueNotFound(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	createTestIssue(t, handler, "LEG", "A run of steps")

	missing := dispatchRequest(t, handler, http.MethodPut, "/api/v1/issues/LEG-999/steps/"+uuid.NewString(),
		implementerStart(daemonSessionOf("LEG")), "alice")
	expectRefusal(t, "a write to LEG-999", missing, http.StatusNotFound, "ISSUE_NOT_FOUND", "LEG-999")
	unrouted := sessionRequest(t, handler, http.MethodPut, "/api/v1/issues/LEG-999/no-such-records/"+uuid.NewString(),
		implementerStart(daemonSessionOf("LEG")))
	if unrouted.Code != http.StatusNotFound || strings.Contains(unrouted.Body.String(), "ISSUE_NOT_FOUND") {
		t.Fatalf("a write to a route no row serves: status=%d body=%s, want a 404 without ISSUE_NOT_FOUND", unrouted.Code, unrouted.Body.String())
	}
}

// The read of an issue Dispatch does not hold answers as the read of the issue itself does, 404
// NOT_FOUND, so a mistyped key never reads as an issue Legion never ran; and that answer is the
// handler's, not the router's "no route" of a Dispatch older than the route. An issue Dispatch
// holds that no step ran on still reads 200 and no task.
func TestAnUnknownIssueReadsAsTheIssueRead(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "An issue Legion never ran")

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/LEG-999", nil, "alice")
	expectRefusal(t, "the issue read of LEG-999", read, http.StatusNotFound, "NOT_FOUND")
	steps := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/LEG-999/steps", nil, "alice")
	if steps.Code != read.Code || strings.TrimSpace(steps.Body.String()) != strings.TrimSpace(read.Body.String()) {
		t.Fatalf("the steps of LEG-999: status=%d body=%s, want the issue read's status=%d body=%s",
			steps.Code, steps.Body.String(), read.Code, read.Body.String())
	}
	if refusal := decodeBody[refusalAnswer](t, steps); strings.HasPrefix(refusal.Error, "no route") {
		t.Fatalf("the steps of LEG-999 answer the router's refusal %q, want the handler's", refusal.Error)
	}

	held := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
	if want := `{"issue":"` + issue + `","tasks":[]}`; held.Code != http.StatusOK || strings.TrimSpace(held.Body.String()) != want {
		t.Fatalf("the steps of %s, which no step ran on: status=%d body=%s, want 200 %s", issue, held.Code,
			held.Body.String(), want)
	}
}

// recordedEvent is one record event (step.recorded, plan.recorded) as its row of events stands:
// the owner columns and seq of the row, its actor and wake, and its payload read as P.
type recordedEvent[P any] struct {
	ID       int64
	IssueKey *string
	Seq      int
	Actor    model.Actor
	Notify   bool
	Record   P
}

// recordedEventsOf is every event of eventType whose payload names issue, oldest first, read from
// the events table: a record event is a row no issue owns, so no issue event list serves it, and
// the row is found by the issue its payload names. It reads every such row, issue-owned or not, so
// a test can hold the row to the owner it must not have.
func recordedEventsOf[P any](t *testing.T, database *store.Store, issue, eventType string) []recordedEvent[P] {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, issue_key, seq, actor, notify, payload from events
		where type = $1 and payload ->> 'issue' = $2 order by id`, eventType, issue)
	if err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, issue, err)
	}
	defer rows.Close()
	var recorded []recordedEvent[P]
	for rows.Next() {
		var event recordedEvent[P]
		var actor, payload []byte
		if err := rows.Scan(&event.ID, &event.IssueKey, &event.Seq, &actor, &event.Notify, &payload); err != nil {
			t.Fatalf("scan a %s event of %s: %v", eventType, issue, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode a %s actor %s: %v", eventType, actor, err)
		}
		if err := json.Unmarshal(payload, &event.Record); err != nil {
			t.Fatalf("decode a %s payload %s: %v", eventType, payload, err)
		}
		recorded = append(recorded, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, issue, err)
	}
	return recorded
}

// stepEventsOf is every step.recorded of issue, oldest first.
func stepEventsOf(t *testing.T, database *store.Store, issue string) []recordedEvent[model.StepRecordedEventPayload] {
	t.Helper()
	return recordedEventsOf[model.StepRecordedEventPayload](t, database, issue, model.StepRecordedEventType)
}

// ownedByNoIssue fails the test where a record event of issue is a row an issue owns or holds a
// sequence of it: such a row would move the issue's last_seq, which every expected_sequence fence
// and the unread dot read.
func ownedByNoIssue[P any](t *testing.T, issue string, recorded []recordedEvent[P]) {
	t.Helper()
	for _, event := range recorded {
		if event.IssueKey != nil || event.Seq != 0 {
			t.Fatalf("a record event of %s is owned by issue %v at seq %d, want a row no issue owns at seq 0",
				issue, event.IssueKey, event.Seq)
		}
	}
}

// stepRead is the record of run id as the steps read of issue lists it, a read apart from the
// write's own answer.
func stepRead(t *testing.T, handler http.Handler, issue, id string) model.StepRecord {
	t.Helper()
	steps := stepsOf(t, handler, issue)
	index := slices.IndexFunc(steps, func(step model.StepRecord) bool { return step.ID == id })
	if index < 0 {
		t.Fatalf("the steps read of %s lists no run %s", issue, id)
	}
	return steps[index]
}

// Each write that sets a field appends one step.recorded about its issue, as a row no issue owns,
// under the daemon's session and waking nobody, carrying the record as the steps read lists it
// after the write and the fields it set, in the order the store states them; the start and the end
// of one run are two events, a write sent again is none, and the end of a run that failed carries
// its result with the step it returned its task to. The outbox's test captures the events as the
// bus carries them (outbox's TestAStepRecordedGoesOutQuietOnItsRecordSubjectAlone).
func TestAStepWriteAppendsItsEvent(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newStepTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	daemon := daemonSessionOf("LEG")

	const id = "7a1c0d2e-3b4f-4a5b-8c6d-7e8f9a0b1c2d"
	putStepOK(t, handler, issue, id, implementerStart(daemon))
	recorded := stepEventsOf(t, database, issue)
	if len(recorded) != 1 {
		t.Fatalf("the start appended %d step.recorded events, want one", len(recorded))
	}
	start := recorded[0]
	if start.Actor.Kind != "session" || start.Actor.ID != legionDaemonSessionOf(issue) || start.Notify {
		t.Fatalf("the start's event is by %+v, notify %t, want the daemon's session %s and no wake",
			start.Actor, start.Notify, legionDaemonSessionOf(issue))
	}
	if read := stepRead(t, handler, issue, id); !reflect.DeepEqual(start.Record.StepRecord, read) {
		t.Fatalf("the start's event carries %+v, want the record the steps read lists, %+v", start.Record.StepRecord, read)
	}
	// The event names the run's workflow node by its id, which a copy of the node row is keyed by,
	// and holds what the start sent, each value read off the body (implementerStart) rather than off
	// the steps read, which shares the event's own conversion.
	if run := start.Record.StepRecord; run.ID != id || run.Issue != issue || run.Task != "default" || run.Step != 2 ||
		run.Kind != "step" || run.Role != "implementer" || run.Type != "implementation" || run.Generation != 1 ||
		run.Agent != "legion-leg-leg-1-implementer" || run.StartedAt == nil || !run.StartedAt.Equal(stepStart) ||
		run.EndedAt != nil || run.Result != "" || run.Attempt != 1 {
		t.Fatalf("the start's event carries %+v, want run %s of %s: the implementer's step 2 of task default, generation 1, attempt 1, its agent, started at %s",
			run, id, issue, stepStart)
	}
	wantStart := []string{"issue", "generation", "task", "kind", "step", "role", "type", "agent", "started_at"}
	if !slices.Equal(start.Record.Changed, wantStart) {
		t.Fatalf("the start's event names %v changed, want %v", start.Record.Changed, wantStart)
	}

	putStepOK(t, handler, issue, id, implementerStart(daemon))
	if again := stepEventsOf(t, database, issue); len(again) != 1 {
		t.Fatalf("the start sent again left %d step.recorded events, want the one the first write appended", len(again))
	}

	putStepOK(t, handler, issue, id, withFields(implementerEnd(daemon, "failed", stepEnd), map[string]any{"returned_to": 1}))
	recorded = stepEventsOf(t, database, issue)
	if len(recorded) != 2 {
		t.Fatalf("the end left %d step.recorded events, want the start's and its own", len(recorded))
	}
	end := recorded[1]
	if read := stepRead(t, handler, issue, id); !reflect.DeepEqual(end.Record.StepRecord, read) {
		t.Fatalf("the end's event carries %+v, want the record the steps read lists, %+v", end.Record.StepRecord, read)
	}
	if run := end.Record.StepRecord; run.Result != "failed" || run.ReturnedTo == nil || *run.ReturnedTo != 1 ||
		run.EndedAt == nil || !run.EndedAt.Equal(stepEnd) || run.Model != "anthropic/claude-opus-5" ||
		run.StartedAt == nil || !run.StartedAt.Equal(stepStart) || run.ID != id {
		t.Fatalf("the end's event carries %+v, want run %s failed back to step 1, ended at %s by anthropic/claude-opus-5, still started at %s: a send-back names the step it went back to",
			run, id, stepEnd, stepStart)
	}
	wantEnd := []string{"model", "result", "ended_at", "returned_to"}
	if !slices.Equal(end.Record.Changed, wantEnd) {
		t.Fatalf("the end's event names %v changed, want %v", end.Record.Changed, wantEnd)
	}
	ownedByNoIssue(t, issue, recorded)
}

// The rating, experiment and commit-set routes each append one step.recorded on a run that holds
// its identity already, naming in changed the fields that route set and no other.
func TestEachStepRouteNamesTheFieldsItSet(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newStepTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "LEG", "Runs written by each route")
	daemon := daemonSessionOf("LEG")
	retro, drawn, committed := uuid.NewString(), uuid.NewString(), uuid.NewString()
	started := map[string]any{"started_at": stepStart.Format(time.RFC3339)}
	putStepOK(t, handler, issue, retro, withFields(retroIdentity(daemon, 1), started))
	putStepOK(t, handler, issue, drawn, withFields(stepIdentity(daemon), started))
	putStepOK(t, handler, issue, committed, withFields(stepIdentity(daemon), started))
	for _, write := range []struct {
		name, id, route string
		body            map[string]any
		changed         []string
	}{
		{"a rating", retro, "rating", withFields(retroIdentity(daemon, 1), map[string]any{"rating": 3, "rating_reason": "The plan fit the work."}), []string{"rating", "rating_reason"}},
		{"an experiment", drawn, "experiment", withFields(stepIdentity(daemon), map[string]any{"experiment": "planning", "variant": "b"}), []string{"experiment", "variant"}},
		{"a commit set", committed, "commit-set", withFields(stepIdentity(daemon), map[string]any{"start_commit": headX, "fix_check": "k-ci"}), []string{"start_commit", "fix_check"}},
	} {
		before := len(stepEventsOf(t, database, issue))
		response := daemonStepRequest(t, handler, "/api/v1/issues/"+issue+"/steps/"+write.id+"/"+write.route, write.body)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", write.name, response.Code, response.Body.String())
		}
		recorded := stepEventsOf(t, database, issue)
		if len(recorded) != before+1 {
			t.Fatalf("%s appended %d step.recorded events, want one", write.name, len(recorded)-before)
		}
		event := recorded[len(recorded)-1].Record
		if event.ID != write.id || !slices.Equal(event.Changed, write.changed) {
			t.Fatalf("%s's event names run %s and %v changed, want run %s and %v", write.name, event.ID, event.Changed, write.id, write.changed)
		}
		if read := stepRead(t, handler, issue, write.id); !reflect.DeepEqual(event.StepRecord, read) {
			t.Fatalf("%s's event carries %+v, want the record the steps read lists, %+v", write.name, event.StepRecord, read)
		}
	}
}

// A record and its event cannot part, for a step and for a plan, which share one tail
// (commitRecordWrite). A trigger that refuses the event's insert rolls the whole write back, so
// the issue holds neither the record nor the event; with the trigger gone the same write lands
// both.
func TestARecordWriteRolledBackAppendsNoEventAndNoRecord(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newStepTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	daemon := daemonSessionOf("LEG")
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_record_event() returns trigger language plpgsql as $$
		begin raise exception 'no record event'; end $$;
		create trigger refuse_record_event before insert on events
		for each row when (new.type in ('step.recorded', 'plan.recorded')) execute function refuse_record_event()
	`); err != nil {
		t.Fatalf("refuse the record events in the database: %v", err)
	}
	plans := func() int {
		read, err := workflowstore.IssuesPlans(t.Context(), database.Pool, []string{issue})
		if err != nil {
			t.Fatalf("read the plans of %s: %v", issue, err)
		}
		return len(read[issue].Versions)
	}

	step, plan := uuid.NewString(), uuid.NewString()
	if refused := putStep(t, handler, issue, step, implementerStart(daemon)); refused.Code != http.StatusInternalServerError {
		t.Fatalf("the step write whose event the database refused: status=%d body=%s, want 500", refused.Code, refused.Body.String())
	}
	if refused := putPlanRecord(t, handler, issue, plan, defaultPlanBody(daemon, 1)); refused.Code != http.StatusInternalServerError {
		t.Fatalf("the plan write whose event the database refused: status=%d body=%s, want 500", refused.Code, refused.Body.String())
	}
	if steps, versions := len(stepsOf(t, handler, issue)), plans(); steps != 0 || versions != 0 {
		t.Fatalf("the issue holds %d step records and %d plan versions after the rolled-back writes, want none: a record outlived its event", steps, versions)
	}
	if steps, planned := len(stepEventsOf(t, database, issue)), len(planEventsOf(t, database, issue)); steps != 0 || planned != 0 {
		t.Fatalf("the rolled-back writes left %d step.recorded and %d plan.recorded events, want none", steps, planned)
	}

	if _, err := database.Pool.Exec(t.Context(), `drop trigger refuse_record_event on events`); err != nil {
		t.Fatalf("take the refusal off: %v", err)
	}
	putStepOK(t, handler, issue, step, implementerStart(daemon))
	putPlanRecordOK(t, handler, issue, plan, defaultPlanBody(daemon, 1))
	if steps, versions := len(stepsOf(t, handler, issue)), plans(); steps != 1 || versions != 1 {
		t.Fatalf("with the refusal gone the writes left %d step records and %d plan versions, want one of each", steps, versions)
	}
	if steps, planned := len(stepEventsOf(t, database, issue)), len(planEventsOf(t, database, issue)); steps != 1 || planned != 1 {
		t.Fatalf("with the refusal gone the writes left %d step.recorded and %d plan.recorded events, want one of each", steps, planned)
	}
}

// issueRowState is what a write of the issue's own row would change: the row's version (xmin),
// its last_seq and its updated_at, read in one statement.
type issueRowState struct {
	Version   string
	LastSeq   int64
	UpdatedAt time.Time
}

// issueRowStateOf reads issueRowState of key.
func issueRowStateOf(t *testing.T, database *store.Store, key string) issueRowState {
	t.Helper()
	var state issueRowState
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text, last_seq, updated_at from issues where key = $1`,
		key).Scan(&state.Version, &state.LastSeq, &state.UpdatedAt); err != nil {
		t.Fatalf("read the row of %s: %v", key, err)
	}
	return state
}

// A step write and its step.recorded leave the issue's row as it was: its version, last_seq and
// updated_at. That is what lets lockRecordedIssue take the issue's owner lock shared: no part of a
// record write writes the row. The events of the issue's own list do not include the records,
// which no issue owns, though both writes appended one.
func TestAStepWriteLeavesTheIssueRowAlone(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newStepTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "LEG", "A run that moves nothing of its issue")
	daemon := daemonSessionOf("LEG")
	before := issueRowStateOf(t, database, issue)

	id := uuid.NewString()
	putStepOK(t, handler, issue, id, implementerStart(daemon))
	putStepOK(t, handler, issue, id, implementerEnd(daemon, "passed", stepEnd))
	if after := issueRowStateOf(t, database, issue); after != before {
		t.Fatalf("a step's start and end moved the row of %s from %+v to %+v, want it as it was", issue, before, after)
	}
	if recorded := stepEventsOf(t, database, issue); len(recorded) != 2 {
		t.Fatalf("the start and the end appended %d step.recorded events, want two", len(recorded))
	}
	if listed := issueEventsOfType(t, handler, issue, model.StepRecordedEventType); len(listed) != 0 {
		t.Fatalf("the events of %s list %d step.recorded, want none: no issue owns a record", issue, len(listed))
	}
}

// A write fenced on a reading the issue's events stood at (expected_sequence) still lands after a
// step write came between the reading and the write: the step's record is no event of the issue,
// so the reading still stands. The Legion daemon's own writes are fenced so, on the issue as it read
// it, while its own step writes go on beside them. The same reading is refused once a write of the
// issue's own came after it, so the fence is still live.
func TestAFencedWriteAfterAStepWriteLands(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newStepTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "LEG", "A fenced write beside a run")
	daemon := daemonSessionOf("LEG")
	reading := issueRowStateOf(t, database, issue).LastSeq

	run := uuid.NewString()
	putStepOK(t, handler, issue, run, implementerStart(daemon))
	// The step write did append its record, so the fence below stands beside a real record event
	// rather than beside a write that appended nothing.
	if recorded := stepEventsOf(t, database, issue); len(recorded) != 1 || recorded[0].Record.ID != run {
		t.Fatalf("the step write left %d step.recorded events of %s, want one of run %s", len(recorded), issue, run)
	} else {
		ownedByNoIssue(t, issue, recorded)
	}
	fenced := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"title": "Written beside a run", "expected_sequence": reading}, "alice")
	if fenced.Code != http.StatusOK {
		t.Fatalf("the write fenced on %d after a step write: status=%d body=%s, want 200: a step record is no event of the issue",
			reading, fenced.Code, fenced.Body.String())
	}
	refused := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"title": "Written after a person's write", "expected_sequence": reading}, "alice")
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "ISSUE_CHANGED" {
		t.Fatalf("the write fenced on %d after a person's write: status=%d body=%s, want 409 ISSUE_CHANGED",
			reading, refused.Code, refused.Body.String())
	}
}

// Each value outside its form is refused 400 with its field named, and a body Dispatch cannot
// decode is the package's own 400; none is a 500, and none writes a record.
func TestAStepWriteRefusesItsBadValues(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	daemon := daemonSessionOf("LEG")
	start := implementerStart(daemon)
	without := func(field string) map[string]any {
		body := maps.Clone(start)
		delete(body, field)
		return body
	}

	for _, row := range []struct {
		name, id string
		body     map[string]any
		field    string
	}{
		{"a kind that is no kind", "", withFields(start, map[string]any{"kind": "phase"}), "kind"},
		{"a result that is no result", "", withFields(start, map[string]any{"result": "done", "ended_at": stepEnd}), "result"},
		{"an end with no result", "", withFields(start, map[string]any{"ended_at": stepEnd}), "ended_at"},
		{"a result with no end", "", withFields(start, map[string]any{"result": "passed"}), "result"},
		{"a step returned to by a run that passed", "", withFields(start, map[string]any{"result": "passed", "ended_at": stepEnd, "returned_to": 2}), "returned_to"},
		{"a retro returned to by a run that passed", "", withFields(start, map[string]any{"result": "passed", "ended_at": stepEnd, "returned_to": 0}), "returned_to"},
		{"a returned_to below 0", "", withFields(start, map[string]any{"result": "failed", "ended_at": stepEnd, "returned_to": -1}), "returned_to -1"},
		{"a step returned to by a write that names no result", "", withFields(start, map[string]any{"returned_to": 2}), `this write's result is ""`},
		{"a first write with no task", "", without("task"), "does not name its task:"},
		{"a first write with no kind", "", without("kind"), "does not name its kind:"},
		{"a first write with no step", "", without("step"), "does not name its step:"},
		{"a first write with no role", "", without("role"), "does not name its role:"},
		{"a first write with no generation", "", without("generation"), "does not name its generation:"},
		{"a generation that is no run", "", withFields(start, map[string]any{"generation": 0}), "generation"},
		{"a place below 0", "", withFields(without("kind"), map[string]any{"step": -1}), "0 or more"},
		{"a step of kind step at place 0", "", withFields(start, map[string]any{"step": 0}), "count from 1"},
		{"a retro at a step's place", "", withFields(start, map[string]any{"kind": "retro", "type": ""}), "its step is 0"},
		{"a merge at a step's place", "", withFields(start, map[string]any{"kind": "merge", "type": "", "role": "merger"}), "its step is 0"},
		{"a role that is no role", "", withFields(start, map[string]any{"role": "Implementer"}), "role"},
		{"a type that is no type", "", withFields(start, map[string]any{"type": "Review"}), "type"},
		{"a retro with a type", "", withFields(start, map[string]any{"kind": "retro", "step": 0}), "type"},
		{"a merge with a type", "", withFields(start, map[string]any{"kind": "merge", "step": 0, "role": "merger"}), "type"},
		{"a report that is no uuid", "", withFields(start, map[string]any{"result": "passed", "ended_at": stepEnd, "report": "plan-1"}), "report"},
		{"a task that is no task id", "", withFields(start, map[string]any{"task": "Default"}), "task"},
		{"an id that is no uuid", "not-a-uuid", start, "id"},
		{"a start before the UTC year range", "", withFields(start, map[string]any{"started_at": "0000-01-01T00:00:00+01:00"}), "started_at"},
		{"a start after the UTC year range", "", withFields(start, map[string]any{"started_at": "9999-12-31T23:59:59-01:00"}), "started_at"},
		{"an end before the UTC year range", "", withFields(start, map[string]any{"result": "failed", "ended_at": "0000-01-01T00:00:00+01:00"}), "ended_at"},
		{"an end after the UTC year range", "", withFields(start, map[string]any{"result": "failed", "ended_at": "9999-12-31T23:59:59-01:00"}), "ended_at"},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := cmp.Or(row.id, uuid.NewString())
			expectRefusal(t, row.name, putStep(t, handler, issue, id, row.body), http.StatusBadRequest, contracts.StepInputCode, row.field)
		})
	}
	for name, raw := range map[string]string{
		"a body that is not JSON":   `{"task":`,
		"a step that is no number":  `{"actor":{"kind":"session","id":"legion-daemon:LEG"},"step":"two"}`,
		"a start that is no moment": `{"actor":{"kind":"session","id":"legion-daemon:LEG"},"started_at":"yesterday"}`,
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+uuid.NewString(), bytes.NewReader([]byte(raw)))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer agent-token")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			expectRefusal(t, name, response, http.StatusBadRequest, "INVALID_JSON")
		})
	}
	if steps := stepsOf(t, handler, issue); len(steps) != 0 {
		t.Fatalf("the refused writes left %d records, want none", len(steps))
	}
}

// Normalizing an offset must keep a moment readable at either end of the JSON timestamp range.
func TestAStepMomentAtTheUTCYearBoundsIsReadable(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	for _, row := range []struct{ input, want string }{
		{"0000-01-01T01:00:00+01:00", "0000-01-01T00:00:00Z"},
		{"9999-12-31T22:59:59-01:00", "9999-12-31T23:59:59Z"},
	} {
		id := uuid.NewString()
		written := putStepOK(t, handler, issue, id, withFields(implementerStart(daemonSessionOf("LEG")), map[string]any{"started_at": row.input}))
		if written.StartedAt == nil || written.StartedAt.Format(time.RFC3339Nano) != row.want {
			t.Fatalf("the write of %s answers %s, want start %s", row.input, asJSON(t, written), row.want)
		}
		if step := stepOf(t, handler, issue, id); step.StartedAt == nil || step.StartedAt.Format(time.RFC3339Nano) != row.want {
			t.Fatalf("the read lists %s, want start %s", asJSON(t, step), row.want)
		}
	}
}

// The start and the end of one new run, sent at once, both land, and the record holds the fields
// of each: the second write waits for the first and reads what it wrote.
func TestTwoPutsOfOneStepAtOneTimeKeepBoth(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	daemon := daemonSessionOf("LEG")
	start := implementerStart(daemon)
	end := implementerEnd(daemon, "passed", stepEnd)

	const rounds = 20
	ids := make([]string, rounds)
	for round := range rounds {
		ids[round] = uuid.NewString()
		release := make(chan struct{})
		responses := make([]*httptest.ResponseRecorder, 2)
		var sent sync.WaitGroup
		for index, body := range []map[string]any{start, end} {
			request := handler.request(t, "/api/v1/issues/"+issue+"/steps/"+ids[round], body)
			sent.Go(func() {
				<-release
				responses[index] = httptest.NewRecorder()
				handler.ServeHTTP(responses[index], request)
			})
		}
		close(release)
		sent.Wait()
		for index, response := range responses {
			if response.Code != http.StatusOK {
				t.Fatalf("round %d, write %d: status=%d body=%s, want 200", round, index, response.Code, response.Body.String())
			}
		}
	}

	steps := stepsOf(t, handler, issue)
	byID := map[string]model.StepRecord{}
	for _, step := range steps {
		if _, twice := byID[step.ID]; twice {
			t.Fatalf("the read lists %s twice", step.ID)
		}
		byID[step.ID] = step
	}
	for round, id := range ids {
		step, listed := byID[id]
		if !listed || step.StartedAt == nil || !step.StartedAt.Equal(stepStart) || step.Agent == "" ||
			step.Result != "passed" || step.EndedAt == nil || !step.EndedAt.Equal(stepEnd) || step.Model == "" {
			t.Fatalf("round %d: the read lists %s, want the start's started_at and agent beside the end's result, ended_at and model", round, asJSON(t, step))
		}
	}
	if len(steps) != rounds {
		t.Fatalf("the read lists %d records, want one for each of the %d rounds", len(steps), rounds)
	}
}

// A second end of one run lands and changes nothing: the run keeps its first end.
func TestAnEndPutTwiceKeepsItsFirstEnd(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	id := uuid.NewString()
	putStepOK(t, handler, issue, id, implementerStart(daemonSessionOf("LEG")))
	putStepOK(t, handler, issue, id, implementerEnd(daemonSessionOf("LEG"), "stopped", stepEnd))

	again := putStepOK(t, handler, issue, id, implementerEnd(daemonSessionOf("LEG"), "passed", stepEnd.Add(time.Hour)))
	if again.Result != "stopped" || again.EndedAt == nil || !again.EndedAt.Equal(stepEnd) {
		t.Fatalf("the second end answers %s, want the first end, stopped at %s", asJSON(t, again), stepEnd)
	}
	if steps := stepsOf(t, handler, issue); len(steps) != 1 || steps[0].Result != "stopped" || !steps[0].EndedAt.Equal(stepEnd) {
		t.Fatalf("the read lists %+v, want the one run ended stopped at %s", steps, stepEnd)
	}
}

// putExperiment writes body as the experiment and the variant of the run id of issue, over the
// credential the deployment configured for its daemon.
func putExperiment(t *testing.T, handler *daemonStepHandler, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return daemonStepRequest(t, handler, "/api/v1/issues/"+issue+"/steps/"+id+"/experiment", body)
}

// The experiment a draw put an issue in and the variant it drew reach a run's record on a route of
// their own, which takes the step write's body with the two, both required: decodeJSON ignores a
// member a route does not declare, so the step route drops the pair, and a Dispatch older than the
// experiment route answers it its router's NOT_FOUND rather than a 200 that loses them. The write
// makes the record where the run's start has not landed, sets each field once, and the read of the
// issue answers both on the run, a start that lands after it included. A body naming neither, or a
// name outside the daemon's rule for the names its settings declare, is 400 STEP_INPUT and writes
// nothing; a second variant leaves the first.
func TestTheExperimentRouteWritesTheVariantOfARun(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of an experiment")
	daemon := daemonSessionOf("LEG")
	id := uuid.NewString()
	variant := func(step model.StepRecord) string {
		if step.Experiment == nil || step.Variant == nil {
			return fmt.Sprintf("%v/%v", step.Experiment, step.Variant)
		}
		return *step.Experiment + "/" + *step.Variant
	}

	written := putExperiment(t, handler, issue, id, withFields(stepIdentity(daemon), map[string]any{"experiment": "planning", "variant": "b"}))
	if written.Code != http.StatusOK {
		t.Fatalf("write the variant of %s: status=%d body=%s, want 200", id, written.Code, written.Body.String())
	}
	if got := variant(decodeBody[model.StepRecord](t, written)); got != "planning/b" {
		t.Fatalf("the write answers the variant %s, want planning/b", got)
	}
	putStepOK(t, handler, issue, id, implementerStart(daemon))
	if step := stepOf(t, handler, issue, id); variant(step) != "planning/b" || step.StartedAt == nil {
		t.Fatalf("the read lists %s, want the run started with the variant planning/b", asJSON(t, step))
	}

	dropped := uuid.NewString()
	putStepOK(t, handler, issue, dropped, withFields(implementerStart(daemon), map[string]any{"experiment": "planning", "variant": "b"}))
	if step := stepOf(t, handler, issue, dropped); step.Experiment != nil || step.Variant != nil {
		t.Fatalf("the step route wrote the variant %s, want it dropped as a member the route does not declare", variant(step))
	}

	neither := putExperiment(t, handler, issue, uuid.NewString(), stepIdentity(daemon))
	expectRefusal(t, "a variant's write naming neither", neither, http.StatusBadRequest, contracts.StepInputCode,
		"experiment and variant are required")
	alone := putExperiment(t, handler, issue, uuid.NewString(), withFields(stepIdentity(daemon), map[string]any{"experiment": "planning"}))
	expectRefusal(t, "a variant's write naming the experiment alone", alone, http.StatusBadRequest, contracts.StepInputCode,
		"stated together or not at all")
	bad := putExperiment(t, handler, issue, uuid.NewString(), withFields(stepIdentity(daemon), map[string]any{"experiment": "Bad", "variant": "b"}))
	expectRefusal(t, "a variant's write naming the experiment Bad", bad, http.StatusBadRequest, contracts.StepInputCode,
		`experiment "Bad" must match`)

	again := putExperiment(t, handler, issue, id, withFields(stepIdentity(daemon), map[string]any{"experiment": "planning", "variant": "a"}))
	if again.Code != http.StatusOK {
		t.Fatalf("write a second variant of %s: status=%d body=%s, want 200", id, again.Code, again.Body.String())
	}
	if step := stepOf(t, handler, issue, id); variant(step) != "planning/b" {
		t.Fatalf("after a second variant the read lists %s, want the first, planning/b", variant(step))
	}
	if steps := stepsOf(t, handler, issue); len(steps) != 2 {
		t.Fatalf("the read lists %d records, want the two the taken writes made", len(steps))
	}
}

// Only the daemon of the issue's project writes the experiment and the variant of a run, as only
// it writes the run's record: the route checks its writer in its own handler, as the step route and
// the rating route do. A person, an agent's session and the daemon of another project, each
// sending the pair the daemon's own write lands with, are refused 403 STEP_WRITER, whether the
// run's record exists or not, and the run the daemon recorded names no variant; the daemon's write
// of the pair lands, which is the control.
func TestAVariantIsTheDaemonsAlone(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of an experiment")
	run := uuid.NewString()
	putStepOK(t, handler, issue, run, implementerStart(daemonSessionOf("LEG")))
	pair := map[string]any{"experiment": "planning", "variant": "b"}

	for _, id := range []string{run, uuid.NewString()} {
		path := "/api/v1/issues/" + issue + "/steps/" + id + "/experiment"
		person := dispatchRequest(t, handler, http.MethodPut, path, withFields(stepIdentity(nil), pair), "alice")
		expectRefusal(t, "a person's variant of "+id, person, http.StatusForbidden, contracts.StepWriterCode, "legion-daemon:LEG", issue)
		for _, session := range []string{legionDaemonSessionPrefix + "OTHER", "ses_agent"} {
			refused := sessionRequest(t, handler, http.MethodPut, path, withFields(stepIdentity(map[string]any{"kind": "session", "id": session}), pair))
			expectRefusal(t, "a variant of "+id+" as "+session, refused, http.StatusForbidden, contracts.StepWriterCode, "legion-daemon:LEG", issue)
		}
	}
	if steps := stepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != run || steps[0].Experiment != nil || steps[0].Variant != nil {
		t.Fatalf("the refused variants left %s, want the one run %s, with no variant", asJSON(t, steps), run)
	}

	written := putExperiment(t, handler, issue, run, withFields(stepIdentity(daemonSessionOf("LEG")), pair))
	if written.Code != http.StatusOK {
		t.Fatalf("the daemon's variant of %s: status=%d body=%s, want 200", run, written.Code, written.Body.String())
	}
	if step := stepOf(t, handler, issue, run); step.Experiment == nil || *step.Experiment != "planning" || step.Variant == nil || *step.Variant != "b" {
		t.Fatalf("after the daemon's write the read lists %s, want the run with the variant planning/b", asJSON(t, step))
	}

	checkStepRouteRequiresProof(t, "/experiment", map[string]any{
		"experiment": "planning", "variant": "b", "result": "passed", "ended_at": stepEnd,
		"repo": "acme/widgets", "pull_request": 12,
	}, func(t *testing.T, run workflowstore.StepRead) {
		if run.Experiment == nil || run.Experiment.Experiment != "planning" || run.Experiment.Variant != "b" ||
			run.Result != "passed" || run.PullRequest == nil || run.PullRequest.Repo != "acme/widgets" || run.PullRequest.Number != 12 {
			t.Errorf("proven experiment did not store variant, result and pull request: %s", asJSON(t, run))
		}
	})
}

// A backward move to the retro returns to place 0, not to no place. Both delivery orders and a
// later end keep that first return destination in the write's answer and in the issue's read.
func TestAStepReturnedToRetroKeepsPlaceZero(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	for _, endFirst := range []bool{false, true} {
		t.Run(strconv.FormatBool(endFirst), func(t *testing.T) {
			id := uuid.NewString()
			identity := map[string]any{
				"actor": daemonSessionOf("LEG"), "task": "default", "step": 0, "kind": "merge",
				"role": "merger", "type": "", "agent": "legion-leg-leg-1-merger", "generation": 1,
			}
			start := withFields(identity, map[string]any{"started_at": stepStart})
			end := withFields(identity, map[string]any{"ended_at": stepEnd, "result": "failed", "returned_to": 0})
			if !endFirst {
				started := putStepOK(t, handler, issue, id, start)
				if started.ReturnedTo != nil {
					t.Fatalf("a start returned to %v, want no destination", started.ReturnedTo)
				}
			}
			ended := putStepOK(t, handler, issue, id, end)
			if ended.ReturnedTo == nil || *ended.ReturnedTo != 0 {
				t.Fatalf("the end answers %s, want returned_to 0, not null", asJSON(t, ended))
			}
			if endFirst {
				putStepOK(t, handler, issue, id, start)
			}
			again := putStepOK(t, handler, issue, id, withFields(end, map[string]any{"returned_to": 2}))
			if again.ReturnedTo == nil || *again.ReturnedTo != 0 {
				t.Fatalf("the later end answers %s, want the first return to place 0", asJSON(t, again))
			}
			if step := stepOf(t, handler, issue, id); step.ReturnedTo == nil || *step.ReturnedTo != 0 {
				t.Fatalf("the read lists %s, want returned_to 0, not null", asJSON(t, step))
			}
		})
	}
}

// An id the record of one issue holds is refused to a write that names another issue.
func TestAStepOfAnotherIssueIsRefused(t *testing.T) {
	t.Parallel()
	handler := newStepTestHandler(t)
	issues := []string{
		createTestIssue(t, handler, "LEG", "A run of steps"),
		createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "Another run of steps"}, "alice").Key,
	}
	id := uuid.NewString()
	putStepOK(t, handler, issues[0], id, implementerStart(daemonSessionOf("LEG")))

	other := putStep(t, handler, issues[1], id, implementerEnd(daemonSessionOf("LEG"), "passed", stepEnd))
	expectRefusal(t, "the same id on "+issues[1], other, http.StatusConflict, contracts.StepOtherIssueCode, issues[0], issues[1])
	if steps := stepsOf(t, handler, issues[1]); len(steps) != 0 {
		t.Fatalf("%s lists %+v, want nothing", issues[1], steps)
	}
	if steps := stepsOf(t, handler, issues[0]); len(steps) != 1 || steps[0].Result != "" {
		t.Fatalf("%s lists %+v, want its one run, not ended", issues[0], steps)
	}
}

// issueRecordWrite is one of the six records of an issue that only a Legion daemon writes: a
// step, a step's rating, a step's experiment, a step's commits, a plan and the role holders. Each
// is built with an id of its own, so the write lands as a record of its own and its read finds
// that record.
type issueRecordWrite struct {
	name string
	// path is the write's target on issue.
	path func(issue string) string
	// body is the write's body, naming actor as its writer.
	body func(actor map[string]any) map[string]any
	// refusal is the code of the 403 a writer that is not the issue's daemon is refused with.
	refusal string
	// landed fails t unless the read of issue shows what the write stored.
	landed func(t *testing.T, handler http.Handler, issue string)
}

func issueRecordWrites() []issueRecordWrite {
	step, retro, drawn, committed, plan := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	holders := []issueRoleHolder{{Role: "tester", Session: "ses-tester"}}
	return []issueRecordWrite{
		{
			name: "a step", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/steps/" + step },
			body: implementerStart,
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				if read := stepOf(t, handler, issue, step); read.StartedAt == nil || !read.StartedAt.Equal(stepStart) {
					t.Errorf("the step read back is %s, want the run started at %s", asJSON(t, read), stepStart)
				}
			},
		},
		{
			name: "a step rating", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/steps/" + retro + "/rating" },
			body: func(actor map[string]any) map[string]any {
				return withFields(retroIdentity(actor, 1), map[string]any{"rating": 3, "rating_reason": "The plan fit the work."})
			},
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				if read := stepOf(t, handler, issue, retro); read.Rating == nil || *read.Rating != 3 {
					t.Errorf("the retro read back is %s, want its rating 3", asJSON(t, read))
				}
			},
		},
		{
			name: "a step experiment", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/steps/" + drawn + "/experiment" },
			body: func(actor map[string]any) map[string]any {
				return withFields(stepIdentity(actor), map[string]any{"experiment": "planning", "variant": "b"})
			},
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				read := stepOf(t, handler, issue, drawn)
				if read.Experiment == nil || *read.Experiment != "planning" || read.Variant == nil || *read.Variant != "b" {
					t.Errorf("the run read back is %s, want its variant planning/b", asJSON(t, read))
				}
			},
		},
		{
			name: "a step's commits", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/steps/" + committed + "/commit-set" },
			body: func(actor map[string]any) map[string]any {
				return withFields(stepIdentity(actor), map[string]any{"start_commit": headX, "fix_check": "k-ci"})
			},
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				if read := stepOf(t, handler, issue, committed); ptrText(read.StartCommit) != headX || ptrText(read.FixCheck) != "k-ci" {
					t.Errorf("the run read back is %s, want start_commit %s and fix_check k-ci", asJSON(t, read), headX)
				}
			},
		},
		{
			name: "a plan", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/plans/" + plan },
			body: func(actor map[string]any) map[string]any { return defaultPlanBody(actor, 1) },
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				if !holdsPlan(t, handler, issue) {
					t.Errorf("the read of %s's project lists no plan of it", issue)
				}
			},
		},
		{
			name: "the role holders", refusal: "ROLE_HOLDER_FORBIDDEN",
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/role-holders" },
			body: func(actor map[string]any) map[string]any { return map[string]any{"holders": holders, "actor": actor} },
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				read := readRoleHolders(t, handler, issue)
				if len(read.Holders) != 1 || read.Holders[0].Role != "tester" || read.Holders[0].Session != "ses-tester" {
					t.Errorf("the role holders read back are %+v, want tester ses-tester", read.Holders)
				}
			},
		},
	}
}

// expectNoRecordWritten sends one record write and fails t unless it is refused 403 with the
// write's code and leaves both stores as they were: the workflow store's rows (workflowRows), which
// a step, a rating and a plan add to, and the role holders' (countRoleHolders). Each failure is
// reported with t.Errorf, so a row shows its code and its stores together.
func expectNoRecordWritten(t *testing.T, database *store.Store, write issueRecordWrite, send func() *httptest.ResponseRecorder) {
	t.Helper()
	workflow, holders := workflowRows(t, database), countRoleHolders(t, database)
	refused := send()
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != write.refusal {
		t.Errorf("%s: status=%d body=%s, want 403 %s", write.name, refused.Code, refused.Body.String(), write.refusal)
	}
	if after := workflowRows(t, database); after != workflow {
		t.Errorf("the refused write took the workflow store from %d rows to %d, want none written", workflow, after)
	}
	if after := countRoleHolders(t, database); after != holders {
		t.Errorf("the refused write took the role holders from %d rows to %d, want none written", holders, after)
	}
}

// A Legion daemon's own broker token, which names its project, holds legion-status and proves that
// project's daemon's session, writes the records of another project's issue (INFRA-4799), as the
// daemon does when it runs a claim on that issue (`legion claims spawn`): a step, a step's rating,
// a step's experiment, a plan and the role holders, each answered 200 and read back. Each write is
// a subtest of its own on an issue of its own, so each answer is seen whatever the others answer,
// and the read of a plan, which closes the issue it reads (holdsPlan), touches no other write's
// issue.
func TestAnotherProjectsDaemonWritesTheRecordsOfAnIssue(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-daemon-token-of-one-project"
	rig.broker.Says(token, liveDaemonToken(caller.jkt))
	createAdviceProject(t, rig.handler, brokerTestProject)
	createAdviceProject(t, rig.handler, "OTH")
	daemon := daemonSessionOf(brokerTestProject)

	for _, write := range issueRecordWrites() {
		t.Run(write.name, func(t *testing.T) {
			issue := createAdviceIssue(t, rig.handler, "OTH", "Records of another project: "+write.name, nil).Key
			written := rig.serve(caller.presenting(t, http.MethodPut, write.path(issue), token, write.body(daemon)))
			if written.Code != http.StatusOK {
				t.Errorf("%s of %s by the daemon of %s: status=%d body=%s, want 200",
					write.name, issue, brokerTestProject, written.Code, written.Body.String())
				return
			}
			write.landed(t, rig.handler, issue)
		})
	}

	issue := createAdviceIssue(t, rig.handler, "OTH", "The maker owns pull-request fields", nil).Key
	local := daemonStepSender(t, rig, "OTH")
	foreign := daemonStepSender(t, rig, brokerTestProject)
	for _, version := range commitSetVersions {
		for _, maker := range []struct {
			project, otherProject string
			send, other           func(*testing.T, string, any) *httptest.ResponseRecorder
		}{
			{"OTH", brokerTestProject, local, foreign},
			{brokerTestProject, "OTH", foreign, local},
		} {
			t.Run(version+"/"+maker.project, func(t *testing.T) {
				identity := stepIdentity(daemonSessionOf(maker.project))
				pair := map[string]any{"repo": "acme/widgets", "pull_request": 12}
				for _, route := range []struct {
					name, suffix string
					facts        map[string]any
				}{
					{"step", "", map[string]any{"result": "passed", "ended_at": stepEnd}},
					{"experiment", "/experiment", map[string]any{"experiment": "planning", "variant": "b", "result": "passed", "ended_at": stepEnd}},
					{"commit-set", "/commit-set", map[string]any{"start_commit": headX, "end_commit": headY}},
				} {
					t.Run(route.name, func(t *testing.T) {
						id := uuid.NewString()
						path := version + "/issues/" + issue + "/steps/" + id
						body := withFields(withFields(identity, route.facts), pair)
						if route.name != "commit-set" {
							requireStepWrite(t, maker.send(t, path, identity))
							before := storedStep(t, rig.database, issue, id)
							if before.PullRequest != nil || !before.MadeBy.Proven || before.MadeBy.ID != "legion-daemon:"+maker.project {
								t.Fatalf("control run has the wrong maker or already names a pull request: %s", asJSON(t, before))
							}
							answer := maker.other(t, path+route.suffix, withFields(body, map[string]any{"actor": daemonSessionOf(maker.otherProject)}))
							expectStepProofRefusal(t, answer, "legion-daemon:"+maker.project)
							if after := storedStep(t, rig.database, issue, id); !reflect.DeepEqual(after, before) {
								t.Errorf("different proven daemon changed run: before=%s after=%s", asJSON(t, before), asJSON(t, after))
							}
						}
						requireStepWrite(t, maker.send(t, path+route.suffix, body))
						run := storedStep(t, rig.database, issue, id)
						if !run.MadeBy.Proven || run.MadeBy.ID != "legion-daemon:"+maker.project {
							t.Errorf("stored maker=%+v, want a proven session of %s", run.MadeBy, maker.project)
						}
						switch route.name {
						case "step", "experiment":
							assertProofTestPullRequest(t, run)
							if run.Result != "passed" || run.EndedAt == nil || !run.EndedAt.Equal(stepEnd) {
								t.Errorf("stored result and end differ from the request: %s", asJSON(t, run))
							}
							if route.name == "experiment" && (run.Experiment == nil || run.Experiment.Experiment != "planning" || run.Experiment.Variant != "b") {
								t.Errorf("stored experiment=%+v, want planning/b", run.Experiment)
							}
						case "commit-set":
							if run.PullRequest != nil || run.StartCommit != headX || run.EndCommit != headY {
								t.Errorf("commit-set must store the commits without attaching the pull request: %s", asJSON(t, run))
							}
						}
					})
				}
			})
		}
	}
}

// A broker token that names a project and proves a session that is no Legion daemon's writes no
// record of an issue, of its own project or of another: each of the five writes is refused 403
// STEP_WRITER, or 403 ROLE_HOLDER_FORBIDDEN for the role holders, and stores nothing. The project
// the token names makes no writer of these records; only the session of a daemon is one.
func TestARoleSessionWritesNoRecordOfAnIssue(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-role-token-of-one-project"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	createAdviceProject(t, rig.handler, brokerTestProject)
	createAdviceProject(t, rig.handler, "OTH")
	session := map[string]any{"kind": "session", "id": brokerTestSession}

	for _, project := range []string{brokerTestProject, "OTH"} {
		issue := createAdviceIssue(t, rig.handler, project, "Records of "+project, nil).Key
		for _, write := range issueRecordWrites() {
			t.Run(write.name+" of "+issue, func(t *testing.T) {
				expectNoRecordWritten(t, rig.database, write, func() *httptest.ResponseRecorder {
					return rig.serve(caller.presenting(t, http.MethodPut, write.path(issue), token, write.body(session)))
				})
			})
		}
	}
}

// A credential that names no project proves no session, so a body that names the session of
// another project's daemon makes no writer of an issue's records: the shared agent token naming
// legion-daemon:BRK writes no step, rating, experiment, plan or role holders of an OTH issue, each
// refused 403 STEP_WRITER or 403 ROLE_HOLDER_FORBIDDEN with nothing stored, as before INFRA-4799.
// Only a broker token proves the daemon session it writes as.
func TestANoProjectCredentialNamingAnotherProjectsDaemonWritesNoRecord(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	createAdviceProject(t, rig.handler, "OTH")
	issue := createAdviceIssue(t, rig.handler, "OTH", "Records of OTH", nil).Key
	daemon := daemonSessionOf(brokerTestProject)

	for _, write := range issueRecordWrites() {
		t.Run(write.name, func(t *testing.T) {
			expectNoRecordWritten(t, rig.database, write, func() *httptest.ResponseRecorder {
				response := sessionRequest(t, rig.handler, http.MethodPut, write.path(issue), write.body(daemon))
				reason := response.Body.String()
				switch write.name {
				case "a step", "a step experiment", "a step's commits":
					if !strings.Contains(reason, "must prove") || !strings.Contains(reason, "legion-daemon:OTH") ||
						strings.Contains(reason, "acts for no person") {
						t.Errorf("refusal must direct the daemon to prove its session: %s", reason)
					}
				case "a plan", "an attestation":
					if !strings.Contains(reason, "proves legion-daemon:OTH") || strings.Contains(reason, "acts for no person") {
						t.Errorf("refusal must name the daemon session proof: %s", reason)
					}
				case "a step rating":
					if !strings.Contains(reason, "acts for no person") {
						t.Errorf("refusal must still describe the shared-token path: %s", reason)
					}
				}
				return response
			})
		})
	}
}

// A person's own credential names the session of the issue's project's daemon and writes none of
// the daemon's records of the issue: each is refused 403 STEP_WRITER, or 403 ROLE_HOLDER_FORBIDDEN on
// the role holders, and stores nothing. The credentials are a personal token holding person and one
// holding no scope, each naming that session in its body, and two broker tokens that act for their
// person and prove that session: one scoped to its person, which holds person, and a Dispatch
// sign-in's token whose person approved p0 and not person, which holds no person scope. A
// credential acting for a person is never the daemon, whatever session it names or proves. The
// daemon's broker token still writes each record. The shared token still writes the rating.
func TestAPersonsTokenNamingTheDaemonWritesNoRecord(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	createAdviceProject(t, rig.handler, brokerTestProject)
	daemon := daemonSessionOf(brokerTestProject)
	caller := newBrokerCaller(t)
	const daemonToken = "the-daemon-token"
	rig.broker.Says(daemonToken, liveDaemonToken(caller.jkt))
	bearer := func(token string) func(t *testing.T, path string, body map[string]any) *http.Request {
		return func(t *testing.T, path string, body map[string]any) *http.Request {
			return brokerRequest(t, http.MethodPut, path, body, "Bearer "+token, "")
		}
	}
	provingTheDaemon := func(token string, answer ciphertoken.Introspection) func(t *testing.T, path string, body map[string]any) *http.Request {
		answer.Session = legionDaemonSessionPrefix + brokerTestProject
		rig.broker.Says(token, answer)
		return func(t *testing.T, path string, body map[string]any) *http.Request {
			return caller.presenting(t, http.MethodPut, path, token, body)
		}
	}

	for _, person := range []struct {
		name string
		send func(t *testing.T, path string, body map[string]any) *http.Request
	}{
		{"a personal token holding person", bearer(personalTokenHolding(t, rig.database, model.ScopePerson))},
		{"a personal token holding no scope", bearer(personalTokenHolding(t, rig.database))},
		{"a person-scoped broker token proving the daemon's session",
			provingTheDaemon("a-person-scoped-daemon-token", personScopedTokenAnswer(caller.jkt))},
		{"a Dispatch sign-in's token holding p0 and not person, proving the daemon's session",
			provingTheDaemon("a-consented-daemon-token", consentedToken(caller.jkt, model.ScopeP0))},
	} {
		issue := createAdviceIssue(t, rig.handler, brokerTestProject, "Records of "+person.name, nil).Key
		for _, write := range issueRecordWrites() {
			t.Run(person.name+": "+write.name, func(t *testing.T) {
				expectNoRecordWritten(t, rig.database, write, func() *httptest.ResponseRecorder {
					return rig.serve(person.send(t, write.path(issue), write.body(daemon)))
				})
			})
		}
	}

	for _, writer := range []struct {
		name string
		send func(t *testing.T, path string, body map[string]any) *http.Request
	}{
		{"the shared agent token", func(t *testing.T, path string, body map[string]any) *http.Request {
			return brokerRequest(t, http.MethodPut, path, body, "Bearer agent-token", "")
		}},
		{"the daemon's own broker token", func(t *testing.T, path string, body map[string]any) *http.Request {
			return caller.presenting(t, http.MethodPut, path, daemonToken, body)
		}},
	} {
		for _, write := range issueRecordWrites() {
			if writer.name == "the shared agent token" && write.name != "a step rating" {
				continue
			}
			issue := createAdviceIssue(t, rig.handler, brokerTestProject, "Records of "+writer.name+": "+write.name, nil).Key
			t.Run(writer.name+": "+write.name, func(t *testing.T) {
				written := rig.serve(writer.send(t, write.path(issue), write.body(daemon)))
				if written.Code != http.StatusOK {
					t.Errorf("%s of %s: status=%d body=%s, want 200", write.name, issue, written.Code, written.Body.String())
					return
				}
				write.landed(t, rig.handler, issue)
			})
		}
	}
}

// A broker token that proves a Legion daemon's session but holds no legion-status writes none of
// the daemon's records, of an issue of the project it names or of another project's issue: each
// write is refused 403 STEP_WRITER, or 403 ROLE_HOLDER_FORBIDDEN on the role holders, and stores
// nothing. The broker grants legion-status to a daemon's own token alone, so a token that proves a
// daemon's session without it is no daemon's: an account entry's token that names a person and a
// project and was given a daemon's session name, say. The daemon's own token, which holds
// legion-status, writes them (TestAnotherProjectsDaemonWritesTheRecordsOfAnIssue,
// TestAPersonsTokenNamingTheDaemonWritesNoRecord).
func TestADaemonSessionTokenWithoutLegionStatusWritesNoRecord(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-named-token-proving-a-daemon-session"
	answer := liveNamedToken(caller.jkt)
	answer.Session = legionDaemonSessionPrefix + brokerTestProject
	rig.broker.Says(token, answer)
	createAdviceProject(t, rig.handler, brokerTestProject)
	createAdviceProject(t, rig.handler, "OTH")
	daemon := daemonSessionOf(brokerTestProject)

	for _, project := range []string{brokerTestProject, "OTH"} {
		issue := createAdviceIssue(t, rig.handler, project, "Records of "+project+" on a token without legion-status", nil).Key
		for _, write := range issueRecordWrites() {
			t.Run(write.name+" of "+issue, func(t *testing.T) {
				expectNoRecordWritten(t, rig.database, write, func() *httptest.ResponseRecorder {
					return rig.serve(caller.presenting(t, http.MethodPut, write.path(issue), token, write.body(daemon)))
				})
			})
		}
	}
}
