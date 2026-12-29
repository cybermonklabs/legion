package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	stepStart = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	stepEnd   = stepStart.Add(25 * time.Minute)
)

func stepIdentity(actor map[string]any) map[string]any {
	return map[string]any{
		"actor": actor, "task": "default", "step": 2, "kind": "step", "role": "implementer",
		"type": "implementation", "generation": 1,
	}
}

func implementerStart(actor map[string]any) map[string]any {
	body := stepIdentity(actor)
	body["agent"] = "legion-leg-leg-1-implementer"
	body["started_at"] = stepStart
	return body
}

func implementerEnd(actor map[string]any, result string, at time.Time) map[string]any {
	body := stepIdentity(actor)
	body["result"] = result
	body["ended_at"] = at
	body["model"] = "anthropic/claude-opus-5"
	return body
}

func withFields(body map[string]any, more map[string]any) map[string]any {
	merged := maps.Clone(body)
	maps.Copy(merged, more)
	return merged
}

func putStep(t *testing.T, handler http.Handler, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return sessionRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+id, body)
}

func putStepOK(t *testing.T, handler http.Handler, issue, id string, body any) model.StepRecord {
	t.Helper()
	response := putStep(t, handler, issue, id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("write step %s of %s: status=%d body=%s, want 200", id, issue, response.Code, response.Body.String())
	}
	return decodeBody[model.StepRecord](t, response)
}

func readSteps(t *testing.T, handler http.Handler, issue string) model.IssueSteps {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the steps of %s: status=%d body=%s, want 200", issue, response.Code, response.Body.String())
	}
	return decodeBody[model.IssueSteps](t, response)
}

func stepsOf(t *testing.T, handler http.Handler, issue string) []model.StepRecord {
	t.Helper()
	var steps []model.StepRecord
	for _, task := range readSteps(t, handler, issue).Tasks {
		steps = append(steps, task.Steps...)
	}
	return steps
}

func stepOf(t *testing.T, handler http.Handler, issue, id string) model.StepRecord {
	t.Helper()
	steps := stepsOf(t, handler, issue)
	index := slices.IndexFunc(steps, func(step model.StepRecord) bool { return step.ID == id })
	if index < 0 {
		t.Fatalf("the read of %s does not list the run %s", issue, id)
	}
	return steps[index]
}

// If this test fails because it is brittle, delete it.
func TestTheDaemonWritesAStepAndAReaderReadsIt(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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
	raw := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice").Body.String()
	for _, absent := range []string{`"returned_to":null`, `"report":null`} {
		if !strings.Contains(raw, absent) {
			t.Fatalf("the read %s does not carry %s", raw, absent)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARunsSessionReportAndGenerationComeBackAsWritten(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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

func TestASecondRunOfAStepAnswersAttemptTwo(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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

func TestTheReadListsTasksInTheOrderOfTheirFirstStep(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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

func TestAWriteThatNamesAnotherSessionIsRefused(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of steps")
	path := "/api/v1/issues/" + issue + "/steps/"

	person := dispatchRequest(t, handler, http.MethodPut, path+uuid.NewString(), implementerStart(nil), "alice")
	expectRefusal(t, "a person's write", person, http.StatusForbidden, contracts.StepWriterCode)
	for _, session := range []string{legionDaemonSessionPrefix + "OTHER", "ses_agent"} {
		refused := putStep(t, handler, issue, uuid.NewString(), implementerStart(map[string]any{"kind": "session", "id": session}))
		expectRefusal(t, "a write as "+session, refused, http.StatusForbidden, contracts.StepWriterCode)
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

func TestAClosedIssueTakesItsMergeRecord(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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

func TestAnUnknownIssueIsIssueNotFound(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestIssue(t, handler, "LEG", "A run of steps")

	missing := putStep(t, handler, "LEG-999", uuid.NewString(), implementerStart(daemonSessionOf("LEG")))
	expectRefusal(t, "a write to LEG-999", missing, http.StatusNotFound, "ISSUE_NOT_FOUND", "LEG-999")
	unrouted := sessionRequest(t, handler, http.MethodPut, "/api/v1/issues/LEG-999/no-such-records/"+uuid.NewString(),
		implementerStart(daemonSessionOf("LEG")))
	if unrouted.Code != http.StatusNotFound || strings.Contains(unrouted.Body.String(), "ISSUE_NOT_FOUND") {
		t.Fatalf("a write to a route no row serves: status=%d body=%s, want a 404 without ISSUE_NOT_FOUND", unrouted.Code, unrouted.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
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

type recordedEvent[P any] struct {
	ID       int64
	IssueKey *string
	Seq      int
	Actor    model.Actor
	Notify   bool
	Record   P
}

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

func stepEventsOf(t *testing.T, database *store.Store, issue string) []recordedEvent[model.StepRecordedEventPayload] {
	t.Helper()
	return recordedEventsOf[model.StepRecordedEventPayload](t, database, issue, model.StepRecordedEventType)
}

func ownedByNoIssue[P any](t *testing.T, issue string, recorded []recordedEvent[P]) {
	t.Helper()
	for _, event := range recorded {
		if event.IssueKey != nil || event.Seq != 0 {
			t.Fatalf("a record event of %s is owned by issue %v at seq %d, want a row no issue owns at seq 0",
				issue, event.IssueKey, event.Seq)
		}
	}
}

func stepRead(t *testing.T, handler http.Handler, issue, id string) model.StepRecord {
	t.Helper()
	steps := stepsOf(t, handler, issue)
	index := slices.IndexFunc(steps, func(step model.StepRecord) bool { return step.ID == id })
	if index < 0 {
		t.Fatalf("the steps read of %s lists no run %s", issue, id)
	}
	return steps[index]
}

func TestAStepWriteAppendsItsEvent(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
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

func TestEachStepRouteNamesTheFieldsItSet(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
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
		response := sessionRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+write.id+"/"+write.route, write.body)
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

func TestARecordWriteRolledBackAppendsNoEventAndNoRecord(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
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

type issueRowState struct {
	Version   string
	LastSeq   int64
	UpdatedAt time.Time
}

func issueRowStateOf(t *testing.T, database *store.Store, key string) issueRowState {
	t.Helper()
	var state issueRowState
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text, last_seq, updated_at from issues where key = $1`,
		key).Scan(&state.Version, &state.LastSeq, &state.UpdatedAt); err != nil {
		t.Fatalf("read the row of %s: %v", key, err)
	}
	return state
}

func TestAStepWriteLeavesTheIssueRowAlone(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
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

func TestAFencedWriteAfterAStepWriteLands(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "LEG", "A fenced write beside a run")
	daemon := daemonSessionOf("LEG")
	reading := issueRowStateOf(t, database, issue).LastSeq

	run := uuid.NewString()
	putStepOK(t, handler, issue, run, implementerStart(daemon))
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

func TestAStepWriteRefusesItsBadValues(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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

func TestAStepMomentAtTheUTCYearBoundsIsReadable(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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

// If this test fails because it is brittle, delete it.
func TestTwoPutsOfOneStepAtOneTimeKeepBoth(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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
			sent.Go(func() {
				<-release
				data, err := json.Marshal(body)
				if err != nil {
					panic(err)
				}
				request := httptest.NewRequest(http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+ids[round], bytes.NewReader(data))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer agent-token")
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

func TestAnEndPutTwiceKeepsItsFirstEnd(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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

func putExperiment(t *testing.T, handler http.Handler, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return sessionRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+id+"/experiment", body)
}

func TestTheExperimentRouteWritesTheVariantOfARun(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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
	expectRefusal(t, "a variant's write naming neither", neither, http.StatusBadRequest, contracts.StepInputCode)
	alone := putExperiment(t, handler, issue, uuid.NewString(), withFields(stepIdentity(daemon), map[string]any{"experiment": "planning"}))
	expectRefusal(t, "a variant's write naming the experiment alone", alone, http.StatusBadRequest, contracts.StepInputCode)
	bad := putExperiment(t, handler, issue, uuid.NewString(), withFields(stepIdentity(daemon), map[string]any{"experiment": "Bad", "variant": "b"}))
	expectRefusal(t, "a variant's write naming the experiment Bad", bad, http.StatusBadRequest, contracts.StepInputCode)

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

func TestAVariantIsTheDaemonsAlone(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A run of an experiment")
	run := uuid.NewString()
	putStepOK(t, handler, issue, run, implementerStart(daemonSessionOf("LEG")))
	pair := map[string]any{"experiment": "planning", "variant": "b"}

	for _, id := range []string{run, uuid.NewString()} {
		path := "/api/v1/issues/" + issue + "/steps/" + id + "/experiment"
		person := dispatchRequest(t, handler, http.MethodPut, path, withFields(stepIdentity(nil), pair), "alice")
		expectRefusal(t, "a person's variant of "+id, person, http.StatusForbidden, contracts.StepWriterCode)
		for _, session := range []string{legionDaemonSessionPrefix + "OTHER", "ses_agent"} {
			refused := putExperiment(t, handler, issue, id, withFields(stepIdentity(map[string]any{"kind": "session", "id": session}), pair))
			expectRefusal(t, "a variant of "+id+" as "+session, refused, http.StatusForbidden, contracts.StepWriterCode)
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
}

func TestAStepReturnedToRetroKeepsPlaceZero(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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

func TestAStepOfAnotherIssueIsRefused(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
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

type issueRecordWrite struct {
	name    string
	path    func(issue string) string
	body    func(actor map[string]any) map[string]any
	refusal string
	landed  func(t *testing.T, handler http.Handler, issue string)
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

// If this test fails because it is brittle, delete it.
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
}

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

func TestANoProjectCredentialNamingAnotherProjectsDaemonWritesNoRecord(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	createAdviceProject(t, rig.handler, "OTH")
	issue := createAdviceIssue(t, rig.handler, "OTH", "Records of OTH", nil).Key
	daemon := daemonSessionOf(brokerTestProject)

	for _, write := range issueRecordWrites() {
		t.Run(write.name, func(t *testing.T) {
			expectNoRecordWritten(t, rig.database, write, func() *httptest.ResponseRecorder {
				return sessionRequest(t, rig.handler, http.MethodPut, write.path(issue), write.body(daemon))
			})
		})
	}
}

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

func TestPrivateStepRecordFollowsIssueVisibility(t *testing.T) {
	t.Parallel()
	checkOwnerlessRecordVisibility(t, model.StepRecordedEventType, writeSignedSightStep)
}

func TestPrivatePlanRecordFollowsIssueVisibility(t *testing.T) {
	t.Parallel()
	checkOwnerlessRecordVisibility(t, model.PlanRecordedEventType, writeSignedSightPlan)
}

func checkOwnerlessRecordVisibility[T any](t *testing.T, kind string, write func(*testing.T, *privateProjectRig, string, string) recordedEvent[T]) {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), relay: true})
	private := rig.issue(t, privateTestProject, "A private step run", nil)
	public := rig.issue(t, brokerTestProject, "A public step run", nil)
	rig.makePrivate(t)
	path := "/api/v2/issues/" + private
	requireTaken(t, "the full member's token names only the allowed project", rig.send(t, scopedToken, http.MethodGet, path, nil), http.StatusNotFound)
	requireTaken(t, "the token naming the private project sees the original issue", rig.send(t, namingToken, http.MethodGet, path, nil), http.StatusOK)

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, token string) *socketClient {
		t.Helper()
		header := rig.caller.presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=step-record-sight"
		return openLiveSocketAt(t, gws.DefaultDialer, url, header).servedBy(rig.database).read()
	}
	approved, scoped := dial(t, namingToken), dial(t, scopedToken)
	approvedAfter := subscribeEvents(t, approved, "events", nil)
	scopedAfter := subscribeEvents(t, scoped, "events", nil)
	privateRecord := write(t, rig, privateTestProject, private)
	publicRecord := write(t, rig, brokerTestProject, public)
	if privateRecord.ID <= max(approvedAfter, scopedAfter) || publicRecord.ID <= privateRecord.ID {
		t.Fatalf("record positions did not advance beyond both subscriptions: private=%d public=%d", privateRecord.ID, publicRecord.ID)
	}
	marker := rig.issue(t, brokerTestProject, "End of the step record scope control", nil)

	check := func(t *testing.T, rows []model.Event, token string, after int64) {
		t.Helper()
		seen := map[int64]bool{}
		for _, row := range rows {
			if row.ID <= after {
				t.Fatalf("event ids must advance beyond %d, got %d", after, row.ID)
			}
			after = row.ID
			if row.Type != kind {
				continue
			}
			stored := publicRecord
			if row.ID == privateRecord.ID {
				stored = privateRecord
				if token != namingToken {
					t.Errorf("scoped full member received private ownerless %s event %d of %s: %+v", kind, row.ID, private, row.Payload)
				}
			}
			checkOriginalRecord(t, row, stored)
			seen[row.ID] = true
		}
		if !seen[publicRecord.ID] || token == namingToken && !seen[privateRecord.ID] {
			t.Errorf("authorized step records are missing for %s: got %v", token, seen)
		}
	}
	readSocket := func(t *testing.T, client *socketClient) []model.Event {
		t.Helper()
		var rows []model.Event
		for range 64 {
			frame, event := nextEvent(t, client, "events")
			if event.Type == "issue.created" && event.IssueKey != nil && *event.IssueKey == marker {
				return rows
			}
			var row model.Event
			if err := json.Unmarshal(frame.Event, &row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		t.Fatal("the event pulse did not reach the visible marker")
		return nil
	}
	t.Run("live", func(t *testing.T) {
		check(t, readSocket(t, approved), namingToken, approvedAfter)
		check(t, readSocket(t, scoped), scopedToken, scopedAfter)
	})
	t.Run("resumed", func(t *testing.T) {
		for _, reader := range []struct {
			token string
			after int64
		}{{namingToken, approvedAfter}, {scopedToken, scopedAfter}} {
			client := dial(t, reader.token)
			if start := subscribeEventsStart(t, client, "events", &reader.after); !start.ReplayComplete {
				t.Fatalf("the resumed read did not replay committed positions: %+v", start)
			}
			check(t, readSocket(t, client), reader.token, reader.after)
		}
	})
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(route, func(t *testing.T) {
			read := func(token string, after int64, limit int) []model.Event {
				t.Helper()
				path := fmt.Sprintf("%s?after=%d&limit=%d", route, after, limit)
				response := rig.send(t, token, http.MethodGet, path, nil)
				requireTaken(t, path, response, http.StatusOK)
				if strings.HasPrefix(route, "/api/v1/") {
					return decodeBody[[]model.Event](t, response)
				}
				return decodeBody[logPage[model.Event]](t, response).Items
			}
			for _, token := range []string{namingToken, scopedToken} {
				after := min(approvedAfter, scopedAfter)
				rows := awaitHorizonRead(t, rig.database, route, func() []model.Event { return read(token, after, 100) },
					func(rows []model.Event) bool {
						return slices.ContainsFunc(rows, func(row model.Event) bool {
							return row.Type == "issue.created" && row.IssueKey != nil && *row.IssueKey == marker
						})
					}, func(rows []model.Event) string { return fmt.Sprintf("%d rows", len(rows)) })
				check(t, rows, token, after)
			}
			if rows := read(namingToken, privateRecord.ID-1, 1); len(rows) != 1 || rows[0].ID != privateRecord.ID {
				t.Fatalf("the approved one-row page lost the original event position: %+v", rows)
			}
			if rows := read(scopedToken, privateRecord.ID-1, 1); len(rows) != 1 || rows[0].ID != publicRecord.ID {
				t.Errorf("the scoped one-row page did not advance to the next visible record event %d: %+v", publicRecord.ID, rows)
			}
		})
	}
}

// TestALimitedMembersEventsLeaveOutTheRecordsItMayNotRead: a limited member is sent the records of the project it sees and
// none of the private one, live, resumed and in both lists. A record on an issue that it sees comes though its writer is an
// agent of no project, and that agent goes out as the hidden one. Control: let hidesActorOf ask no agent's standing, and
// each of the four names it.
func TestALimitedMembersEventsLeaveOutTheRecordsItMayNotRead(t *testing.T) {
	t.Parallel()
	const limited, unplaced = "limited-record-reader@example.com", "a-daemon-of-no-project"
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), relay: true})
	private := rig.issue(t, privateTestProject, "A private run", nil)
	public := rig.issue(t, brokerTestProject, "A run the limited member sees", nil)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, limited, string(model.MemberFull), "")
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=limited-record-sight", asUser(limited)).
			servedBy(rig.database).read()
	}
	// GET /ws/live refuses a member who is limited already.
	live, resuming := dial(t), dial(t)
	seedMember(t, rig.database, rig.deps, limited, string(model.MemberRestricted), brokerTestProject)
	rig.served.socketAccess.Invalidate()
	since := subscribeEvents(t, live, "events", nil)

	hiddenStep := writeSignedSightStep(t, rig, privateTestProject, private)
	hiddenPlan := writeSignedSightPlan(t, rig, privateTestProject, private)
	var projectless model.Event
	accessWrite(t, rig.database, "append a record whose writer names no project", func(tx pgx.Tx) (err error) {
		projectless, err = rig.deps.Events.Append(t.Context(), tx, model.Event{
			Type: model.StepRecordedEventType, Actor: model.Actor{Kind: "session", ID: unplaced},
			Payload: model.StepRecordedEventPayload{
				StepRecord: model.StepRecord{ID: uuid.NewString(), Issue: public, Task: "default", Step: 1, Kind: "step", Role: "implementer"},
				Changed:    []string{"issue", "role"},
			},
		})
		return err
	})
	withheld := []int64{hiddenStep.ID, hiddenPlan.ID}
	readable := writeSignedSightStep(t, rig, brokerTestProject, public)
	next := rig.issue(t, brokerTestProject, "The event after the records", nil)
	isNext := func(row model.Event) bool {
		return row.Type == "issue.created" && row.IssueKey != nil && *row.IssueKey == next
	}

	check := func(t *testing.T, rows []model.Event) {
		t.Helper()
		served := map[int64]bool{}
		for _, row := range rows {
			served[row.ID] = true
			switch encoded, err := json.Marshal(row); {
			case err != nil:
				t.Fatal(err)
			case strings.Contains(string(encoded), unplaced):
				t.Errorf("the limited member is told the agent of no project: %s", encoded)
			case slices.Contains(withheld, row.ID):
				t.Errorf("the limited member received the withheld %s event %d: %s", row.Type, row.ID, encoded)
			case row.ID == projectless.ID && (row.Actor.Kind != "system" || row.Actor.ID != contracts.DispatchHiddenWorkflowActorID):
				t.Errorf("the record of an agent of no project came from %+v, want the hidden agent", row.Actor)
			case row.ID == readable.ID:
				checkOriginalRecord(t, row, readable)
			}
		}
		for _, id := range []int64{projectless.ID, readable.ID} {
			if !served[id] {
				t.Errorf("the limited member did not receive record %d of an issue that it sees", id)
			}
		}
	}
	readSocket := func(t *testing.T, client *socketClient) []model.Event {
		t.Helper()
		var rows []model.Event
		for range 64 {
			frame, _ := nextEvent(t, client, "events")
			var row model.Event
			if err := json.Unmarshal(frame.Event, &row); err != nil {
				t.Fatal(err)
			}
			if isNext(row) {
				return rows
			}
			rows = append(rows, row)
		}
		t.Fatal("the event after the records did not reach the limited member")
		return nil
	}
	t.Run("live", func(t *testing.T) { check(t, readSocket(t, live)) })
	t.Run("resumed", func(t *testing.T) {
		if start := subscribeEventsStart(t, resuming, "events", &since); !start.ReplayComplete {
			t.Fatalf("the resumed read did not replay committed positions: %+v", start)
		}
		check(t, readSocket(t, resuming))
	})
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(route, func(t *testing.T) {
			check(t, awaitHorizonRead(t, rig.database, route, func() []model.Event {
				path := fmt.Sprintf("%s?after=%d&limit=100", route, since)
				response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, limited)
				requireTaken(t, path, response, http.StatusOK)
				if strings.HasPrefix(route, "/api/v1/") {
					return decodeBody[[]model.Event](t, response)
				}
				return decodeBody[logPage[model.Event]](t, response).Items
			}, func(rows []model.Event) bool { return slices.ContainsFunc(rows, isNext) },
				func(rows []model.Event) string { return fmt.Sprintf("%d rows", len(rows)) }))
		})
	}
	t.Run("control, no row read as a changed log", func(t *testing.T) {
		delivery := socketEventDelivery{
			server: rig.served, ctx: withRequestViewer(rig.served.requestContext(t.Context()), model.BrowserActor(limited)),
		}
		for _, id := range withheld {
			var found bool
			if err := rig.served.deps.Store.Pool.QueryRow(delivery.ctx, `select true from events where id = $1`, id).Scan(&found); !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("the limited member's own read of record %d: found=%t error=%v, want no row", id, found, err)
			}
		}
		gone := model.Event{ID: eventHead(t, rig.database) + 1, Type: model.StepRecordedEventType, CreatedAt: time.Now()}
		if _, _, err := delivery.workflowRecordReader(gone); !errors.Is(err, errSocketEventLogChanged) {
			t.Errorf("a record that the log does not hold: %v, want the error that ends a subscription", err)
		}
	})
}

func writeSignedSightStep(t *testing.T, rig *privateProjectRig, project, issue string) recordedEvent[model.StepRecordedEventPayload] {
	t.Helper()
	id := uuid.NewString()
	token := "step-sight-daemon-" + project
	rig.broker.Says(token, liveDaemonTokenOf(rig.caller.jkt, project))
	response := rig.send(t, token, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+id, implementerStart(daemonSessionOf(project)))
	requireTaken(t, "write a step through the issue's proven daemon", response, http.StatusOK)
	written := decodeBody[model.StepRecord](t, response)
	for _, row := range stepEventsOf(t, rig.database, issue) {
		if row.Record.ID == id {
			if !reflect.DeepEqual(row.Record.StepRecord, written) || row.Record.Issue != issue || row.Actor.ID != legionDaemonSessionOf(issue) {
				t.Fatalf("the stored step disagrees with its own write: response=%+v stored=%+v", written, row)
			}
			return row
		}
	}
	t.Fatalf("the actual step write did not append record %s", id)
	return recordedEvent[model.StepRecordedEventPayload]{}
}

func writeSignedSightPlan(t *testing.T, rig *privateProjectRig, project, issue string) recordedEvent[model.PlanRecordedEventPayload] {
	t.Helper()
	id := uuid.NewString()
	token := "plan-sight-daemon-" + project
	rig.broker.Says(token, liveDaemonTokenOf(rig.caller.jkt, project))
	response := rig.send(t, token, http.MethodPut, "/api/v1/issues/"+issue+"/plans/"+id, defaultPlanBody(daemonSessionOf(project), 1))
	requireTaken(t, "write a plan through the issue's proven daemon", response, http.StatusOK)
	written := decodeBody[model.PlanRecord](t, response)
	recorded := planEventsOf(t, rig.database, issue)
	if len(recorded) != 1 || recorded[0].Record.ID != id || recorded[0].Record.Issue != issue ||
		!reflect.DeepEqual(recorded[0].Record.PlanRecord, written) || recorded[0].Actor.ID != legionDaemonSessionOf(issue) {
		t.Fatalf("the real plan write did not append its exact record: response=%+v stored=%+v", written, recorded)
	}
	return recorded[0]
}

func checkOriginalRecord[T any](t *testing.T, row model.Event, stored recordedEvent[T]) {
	t.Helper()
	if row.ID != stored.ID || row.IssueKey != nil || row.Project != "" || row.Seq != 0 || stored.IssueKey != nil || stored.Seq != 0 ||
		row.Notify || stored.Notify || !stored.Actor.Proven || stored.Actor.Kind != "session" {
		t.Fatalf("the log changed the ownerless record or its position: event=%+v stored=%+v", row, stored)
	}
	encoded, err := json.Marshal(row.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var record T
	if err := json.Unmarshal(encoded, &record); err != nil || !reflect.DeepEqual(record, stored.Record) || !reflect.DeepEqual(row.Actor, stored.Actor) {
		t.Fatalf("the served event differs from its stored actor or payload: event=%+v stored=%+v error=%v", row, stored, err)
	}
}

const recordRevokedReader = "record-reader@example.com"

type recordAccessRaceGate struct {
	armed   atomic.Bool
	ready   chan struct{}
	release chan struct{}
}

type recordAccessRacingQuery struct{}

func (gate *recordAccessRaceGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if query.SQL == access.VisibleProjectsSQL && len(query.Args) > 0 {
		if person, ok := query.Args[0].(*string); ok && person != nil && *person == recordRevokedReader && gate.armed.CompareAndSwap(true, false) {
			return context.WithValue(ctx, recordAccessRacingQuery{}, true)
		}
	}
	if reader, ok := model.SocketReader(ctx); ok && reader.Viewer != nil && reader.Viewer.Person == recordRevokedReader &&
		strings.Contains(query.SQL, "record_visibility as materialized") && gate.armed.CompareAndSwap(true, false) {
		gate.hold(ctx)
	}
	return ctx
}

func (gate *recordAccessRaceGate) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, end pgx.TraceQueryEndData) {
	if end.Err == nil && ctx.Value(recordAccessRacingQuery{}) != nil {
		gate.hold(ctx)
	}
}

func (gate *recordAccessRaceGate) hold(ctx context.Context) {
	close(gate.ready)
	select {
	case <-gate.release:
	case <-ctx.Done():
	}
}

func TestStepRecordUsesTheEventQueryGrantSnapshot(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"rest-v1", "rest-v2", "live", "resumed"} {
		t.Run(surface, func(t *testing.T) {
			gate := &recordAccessRaceGate{ready: make(chan struct{}), release: make(chan struct{})}
			resume := sync.OnceFunc(func() { close(gate.release) })
			defer resume()
			// Drive the real event relay without consuming access notices. The event read must
			// respect the committed grant change before a notice can invalidate the held viewer.
			rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), tracer: gate})
			runRelayBeside(t, rig.served)
			seedPeople(t, rig.database, recordRevokedReader)
			private := rig.issue(t, privateTestProject, "A step whose grant will be revoked", nil)
			public := rig.issue(t, brokerTestProject, "A public step control", nil)
			rig.makePrivate(t)
			by := model.Actor{Kind: "user", ID: brokerTestPerson}
			accessWrite(t, rig.database, "grant the second full member access to the private project", func(tx pgx.Tx) error {
				_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, recordRevokedReader, by)
				return err
			})
			const readerToken = "revocable-step-reader"
			answer := liveNamedToken(rig.caller.jkt)
			answer.Person, answer.Projects = recordRevokedReader, []string{privateTestProject}
			rig.broker.Says(readerToken, answer)
			privatePath := "/api/v2/issues/" + private
			requireTaken(t, "the named credential can read the granted private issue", rig.send(t, readerToken, http.MethodGet, privatePath, nil), http.StatusOK)
			// Settle the cursor before the new records, including the authorized issue/grant writes.
			since := eventHead(t, rig.database)
			var socket *socketClient
			var readResult <-chan *httptest.ResponseRecorder
			var beforeRevoke *recordedEvent[model.StepRecordedEventPayload]
			if strings.HasPrefix(surface, "rest-") {
				path := "/api/v1/events/log"
				if surface == "rest-v2" {
					path = "/api/v2/events"
				}
				request := rig.caller.presenting(t, http.MethodGet, fmt.Sprintf("%s?after=%d", path, since), readerToken, nil)
				done := make(chan *httptest.ResponseRecorder, 1)
				readResult = done
				gate.armed.Store(true)
				go func() { done <- rig.serve(request) }()
			} else {
				server := httptest.NewServer(rig.handler)
				testcleanup.Add(t, server.Close)
				dial := func(token string) *socketClient {
					t.Helper()
					header := rig.caller.presenting(t, http.MethodGet, "/ws/live", token, nil).Header
					return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=record-revocation", header).servedBy(rig.database).read()
				}
				socket = dial(readerToken)
				if surface == "live" {
					since = subscribeEvents(t, socket, "events", nil)
					gate.armed.Store(true)
					beforeRevoke = new(writeSignedSightStep(t, rig, privateTestProject, private))
				} else {
					approved := dial(namingToken)
					since = subscribeEvents(t, approved, "events", nil)
					beforeRevoke = new(writeSignedSightStep(t, rig, privateTestProject, private))
					waitUntil(t, "the resumed record is in the relay's committed range", func() bool {
						relay := rig.served.eventRelay
						relay.mu.Lock()
						defer relay.mu.Unlock()
						return relay.generation != nil && relay.generation.cursor >= beforeRevoke.ID
					})
					gate.armed.Store(true)
					sendEventsSubscribe(t, socket, "events", &since)
					if start := eventsStart(t, socket, "events"); !start.ReplayComplete {
						t.Fatalf("the socket did not enter replay: %+v", start)
					}
				}
			}
			testwait.Receive(t, "the revocable reader holds its viewer before sending records", gate.ready)
			accessWrite(t, rig.database, "remove the same credential's only private grant", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, recordRevokedReader, by)
				return err
			})
			requireTaken(t, "a fresh request using the revoked credential cannot see the private issue", rig.send(t, readerToken, http.MethodGet, privatePath, nil), http.StatusNotFound)
			revocation := eventHead(t, rig.database)
			late := writeSignedSightStep(t, rig, privateTestProject, private)
			visible := writeSignedSightStep(t, rig, brokerTestProject, public)
			marker := rig.issue(t, brokerTestProject, "End of the record grant race", nil)
			if late.ID <= revocation || visible.ID <= late.ID || beforeRevoke != nil && beforeRevoke.ID >= revocation {
				t.Fatalf("the writes did not straddle revocation %d: early=%+v late=%d public=%d", revocation, beforeRevoke, late.ID, visible.ID)
			}
			isMarker := func(row model.Event) bool {
				return row.Type == "issue.created" && row.IssueKey != nil && *row.IssueKey == marker
			}
			approvedRows := awaitHorizonRead(t, rig.database, "the approved reader reaches the public marker", func() []model.Event {
				path := fmt.Sprintf("/api/v2/events?after=%d", since)
				response := rig.send(t, namingToken, http.MethodGet, path, nil)
				requireTaken(t, path, response, http.StatusOK)
				return decodeBody[logPage[model.Event]](t, response).Items
			}, func(rows []model.Event) bool { return slices.ContainsFunc(rows, isMarker) }, func(rows []model.Event) string { return fmt.Sprintf("%d rows", len(rows)) })
			for _, stored := range []*recordedEvent[model.StepRecordedEventPayload]{beforeRevoke, &late, &visible} {
				if stored == nil {
					continue
				}
				index := slices.IndexFunc(approvedRows, func(row model.Event) bool { return row.ID == stored.ID })
				if index < 0 {
					t.Fatalf("the approved reader lost source record %d", stored.ID)
				}
				checkOriginalRecord(t, approvedRows[index], *stored)
			}
			resume()
			var rows []model.Event
			if readResult != nil {
				response := testwait.Receive(t, "the original held global log request returns", readResult)
				requireTaken(t, "read the held global log", response, http.StatusOK)
				if surface == "rest-v1" {
					rows = decodeBody[[]model.Event](t, response)
				} else {
					rows = decodeBody[logPage[model.Event]](t, response).Items
				}
			} else {
				last := since
				for range 64 {
					frame, event := nextEvent(t, socket, "events")
					if event.ID <= last {
						t.Fatalf("socket position reversed: %d after %d", event.ID, last)
					}
					last = event.ID
					var row model.Event
					if err := json.Unmarshal(frame.Event, &row); err != nil {
						t.Fatal(err)
					}
					rows = append(rows, row)
					if isMarker(row) {
						break
					}
				}
			}
			if !slices.ContainsFunc(rows, isMarker) {
				t.Fatal("the held request did not get through the committed public marker")
			}
			index := slices.IndexFunc(rows, func(row model.Event) bool { return row.ID == visible.ID })
			if index < 0 {
				t.Fatal("the revoked reader lost the public step control")
			}
			checkOriginalRecord(t, rows[index], visible)
			for _, row := range rows {
				if row.ID == late.ID || beforeRevoke != nil && row.ID == beforeRevoke.ID {
					t.Errorf("the revoked reader received private %s event %d after grant revocation %d", row.Type, row.ID, revocation)
				}
			}
			if !t.Failed() {
				t.Logf("approved reader retained the exact private records and %s withheld them after revocation %d while serving public record %d", surface, revocation, visible.ID)
			}
		})
	}
}

func TestARecordIsProjectedForTheViewerItsOwnCheckRead(t *testing.T) {
	t.Parallel()
	gate := &recordAccessRaceGate{ready: make(chan struct{}), release: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(gate.release) })
	defer resume()
	// No access notice is consumed, so the page's reader is not resolved again for the grant.
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), tracer: gate})
	runRelayBeside(t, rig.served)
	seedPeople(t, rig.database, recordRevokedReader)
	private := rig.issue(t, privateTestProject, "A step read inside its reader's grant", nil)
	public := rig.issue(t, brokerTestProject, "A public issue whose event resolves the page's reader", nil)
	rig.makePrivate(t)
	const readerToken = "granted-step-reader"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Person, answer.Projects = recordRevokedReader, []string{privateTestProject}
	rig.broker.Says(readerToken, answer)
	requireTaken(t, "read the private issue before the grant", rig.send(t, readerToken, http.MethodGet, "/api/v2/issues/"+private, nil), http.StatusNotFound)

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(token string) *socketClient {
		t.Helper()
		header := rig.caller.presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=record-grant", header).servedBy(rig.database).read()
	}
	socket, approved := dial(readerToken), dial(namingToken)
	since := subscribeEvents(t, approved, "events", nil)
	resolving := seedEvents(t, rig.database, public, 1, 0)
	record := writeSignedSightStep(t, rig, privateTestProject, private)
	waitUntil(t, "the record is in the relay's committed range", func() bool {
		relay := rig.served.eventRelay
		relay.mu.Lock()
		defer relay.mu.Unlock()
		return relay.generation != nil && relay.generation.cursor >= record.ID
	})
	gate.armed.Store(true)
	sendEventsSubscribe(t, socket, "events", &since)
	if start := eventsStart(t, socket, "events"); !start.ReplayComplete {
		t.Fatalf("the socket did not enter replay: %+v", start)
	}
	testwait.Receive(t, "the page to resolve its reader for the first event", gate.ready)
	accessWrite(t, rig.database, "grant the reader the private project", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, recordRevokedReader,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	resume()
	if got := nextEventID(t, socket, "events"); got != resolving {
		t.Fatalf("the page began with event %d, want %d, whose projection resolves the page's reader", got, resolving)
	}
	for range 64 {
		frame, event := nextEvent(t, socket, "events")
		if event.ID != record.ID {
			continue
		}
		var row model.Event
		if err := json.Unmarshal(frame.Event, &row); err != nil {
			t.Fatal(err)
		}
		checkOriginalRecord(t, row, record)
		return
	}
	t.Fatalf("the granted reader never received record %d", record.ID)
}
