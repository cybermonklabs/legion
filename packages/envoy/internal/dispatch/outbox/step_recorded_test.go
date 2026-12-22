package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// update is this package's one -update flag: the fixture tests that -run names write their
// fixture rather than compare with it. TestAStepRecordedGoesOutQuietOnItsRecordSubjectAlone
// rewrites the two record fixtures under packages/contracts/fixtures/dispatch-events, which the
// contracts' schemas read (dispatch-workflow-events.test.ts), and the tests of
// listener_kept_copies_test.go rewrite the listener's fixture keptCopiesFixture.
var update = flag.Bool("update", false, "rewrite the fixture of each test -run names rather than compare with it: packages/contracts/fixtures/dispatch-events/step-recorded.json and plan-recorded.json from the events TestAStepRecordedGoesOutQuietOnItsRecordSubjectAlone publishes, or packages/envoy/cmd/listener/testdata/dispatch-kept-copies.json")

// recordFixtures is the directory of the two record fixtures, from this package's directory.
var recordFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-events")

// recordIssueKey is the issue every record below is about: an issue of project TT, whose Legion
// daemon writes as session legion-daemon:TT, the project of the key by the daemon's own rule.
const recordIssueKey = "TT-1"

// recordWrite puts body to path as the Legion daemon of project TT writes its records: over the
// shared agent token, which proves no session, with the daemon's session named in the body.
func recordWrite(t *testing.T, handler http.Handler, path string, body map[string]any) {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": "legion-daemon:TT"}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the write of %s: %v", path, err)
	}
	request := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("write %s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
	}
}

// The writes of one run of recordIssueKey through Dispatch's own routes, each setting fields of
// its record and so appending one record event: the default plan, the start of the tester's
// step 3, its end, failed and sent back to step 1, and the owner's version 2 of the plan.
const (
	recordPlanID = "3b2a1c0d-4e5f-4a6b-8c7d-8e9f0a1b2c3d"
	recordStepID = "7a1c0d2e-3b4f-4a5b-8c6d-7e8f9a0b1c2d"
	recordOwner  = "4c3b2a1d-5f6e-4b7a-9d8c-9f0e1a2b3c4d"
)

func writeRecordedRun(t *testing.T, handler http.Handler) {
	t.Helper()
	start := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	step := func(more map[string]any) map[string]any {
		body := map[string]any{
			"task": "default", "step": 3, "kind": "step", "role": "tester", "type": "testing", "generation": 1,
		}
		for key, value := range more {
			body[key] = value
		}
		return body
	}
	plan := "/api/v1/issues/" + recordIssueKey + "/plans/" + recordPlanID
	run := "/api/v1/issues/" + recordIssueKey + "/steps/" + recordStepID
	recordWrite(t, handler, plan, map[string]any{
		"generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer"}}},
	})
	recordWrite(t, handler, run, step(map[string]any{"agent": "legion-tt-tt-1-tester", "started_at": start}))
	recordWrite(t, handler, run, step(map[string]any{
		"result": "failed", "ended_at": start.Add(25 * time.Minute), "returned_to": 1, "model": "anthropic/claude-opus-5",
	}))
	recordWrite(t, handler, plan, map[string]any{
		"generation": 1, "source": "owner", "artifact_id": recordOwner, "version": 2,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "tester"}}},
	})
}

// recordRow is one record event's row: its id, type and owner columns.
type recordRow struct {
	id      int64
	typ     string
	issue   *string
	seq     int
	summary string
}

// recordRowsOf is every record event whose payload names issue, oldest first.
func recordRowsOf(t *testing.T, database *store.Store, issue string) []recordRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, type, issue_key, seq from events
		where type = any($1::text[]) and payload ->> 'issue' = $2 order by id`, model.RecordEventTypes, issue)
	if err != nil {
		t.Fatalf("read the record events of %s: %v", issue, err)
	}
	defer rows.Close()
	var recorded []recordRow
	for rows.Next() {
		var row recordRow
		if err := rows.Scan(&row.id, &row.typ, &row.issue, &row.seq); err != nil {
			t.Fatalf("scan a record event of %s: %v", issue, err)
		}
		recorded = append(recorded, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the record events of %s: %v", issue, err)
	}
	return recorded
}

// Each record write goes out once, on its record subject alone - notifications.dispatch.record.
// <PROJECT>.<KEY>.<type> - and on no issue subject, no route, no claimant and no author, though
// the issue has a route and a session's claim: the row is one no issue owns, and the event is
// quiet and notifies nobody. The event it carries states the issue as issue_key and project, its
// own row's id, and seq 0, and carries the record as the route wrote it, with a summary that
// names the run, its result and the step a failed run returned its task to. Under -update it
// writes the two record fixtures the contracts' schemas read; otherwise it holds them to what it
// published, but for each event's id and created_at, which no two runs share.
func TestAStepRecordedGoesOutQuietOnItsRecordSubjectAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	broker := events.NewBroker()
	route := "role:tester"
	seedIssue(t, database, recordIssueKey, &route)
	if _, err := database.Pool.Exec(ctx, `update issues set claimed_by = '{"kind":"session","id":"claimant"}', claimed_at = now() where key = $1`,
		recordIssueKey); err != nil {
		t.Fatalf("claim %s: %v", recordIssueKey, err)
	}
	writeRecordedRun(t, answerRoute(t, database, broker))
	recorded := recordRowsOf(t, database, recordIssueKey)
	wantTypes := []string{"plan.recorded", "step.recorded", "step.recorded", "plan.recorded"}
	if len(recorded) != len(wantTypes) {
		t.Fatalf("the run's writes appended %d record events, want %d", len(recorded), len(wantTypes))
	}

	holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})
	for index, row := range recorded {
		if row.typ != wantTypes[index] || row.issue != nil || row.seq != 0 {
			t.Fatalf("record event %d is a %s of issue %v at seq %d, want a %s no issue owns at seq 0",
				row.id, row.typ, row.issue, row.seq, wantTypes[index])
		}
		published := readEventRow(t, database, row.id)
		want := []string{contracts.DispatchRecordSubject("TT", recordIssueKey, row.typ)}
		if published.publishedAt == nil || !slices.Equal(published.destinations, want) {
			t.Fatalf("record event %d has published_at %v and published_destinations %v, want it published to %v alone",
				row.id, published.publishedAt, published.destinations, want)
		}
	}

	js := client.JS()
	issueConsumer, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: "record-issue", FilterSubject: "notifications.dispatch.issue.>", AckPolicy: natsgo.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("create the issue consumer: %v", err)
	}
	if issueConsumer.NumPending != 0 {
		t.Fatalf("the issue subjects hold %d messages, want none: a record goes out on its record subject alone", issueConsumer.NumPending)
	}
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: "record-family", FilterSubject: "notifications.dispatch.record.>", AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the record consumer: %v", err)
	}
	sub, err := js.PullSubscribe("notifications.dispatch.record.>", "record-family", natsgo.Bind(bus.Stream, "record-family"))
	if err != nil {
		t.Fatalf("bind to the record consumer: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	messages, err := sub.Fetch(len(recorded), natsgo.Context(ctx))
	if err != nil || len(messages) != len(recorded) {
		t.Fatalf("fetched %d record messages, want %d: %v", len(messages), len(recorded), err)
	}
	captured := map[string][]json.RawMessage{}
	for index, message := range messages {
		row := recorded[index]
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatalf("decode %s: %v", message.Subject, err)
		}
		if want := contracts.DispatchRecordSubject("TT", recordIssueKey, row.typ); message.Subject != want || sourceEventID(t, envelope) != row.id {
			t.Fatalf("record message %d is %s of event %s, want %s of event %d", index, message.Subject, envelope.SourceEventID, want, row.id)
		}
		var published struct {
			ID       int64           `json:"id"`
			IssueKey *string         `json:"issue_key"`
			Project  string          `json:"project"`
			Seq      int             `json:"seq"`
			Type     string          `json:"type"`
			Notify   bool            `json:"notify"`
			Quiet    bool            `json:"quiet"`
			Payload  json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &published); err != nil {
			t.Fatalf("decode the event of %s: %v", message.Subject, err)
		}
		if published.ID != row.id || published.IssueKey == nil || *published.IssueKey != recordIssueKey ||
			published.Project != "TT" || published.Seq != 0 || published.Type != row.typ || published.Notify || !published.Quiet {
			t.Fatalf("the event on %s is %+v, want event %d, a quiet %s of issue %s in project TT at seq 0 that notifies nobody",
				message.Subject, published, row.id, row.typ, recordIssueKey)
		}
		// A reader of the bus that builds the envelope from the event as it carries it (Envelope),
		// as the event store's dispatch-outbox route does, gets this very message on this subject
		// alone.
		var carried model.Event
		if err := json.Unmarshal([]byte(envelope.Payload), &carried); err != nil {
			t.Fatalf("decode the event of %s as a model.Event: %v", message.Subject, err)
		}
		rebuilt, subjects, err := Envelope(carried, "")
		if err != nil || !reflect.DeepEqual(rebuilt, envelope) || !slices.Equal(subjects, []string{message.Subject}) {
			t.Fatalf("Envelope of the event on %s answers %+v (%v) on %v, want the envelope published, %+v, on %s alone",
				message.Subject, rebuilt, err, subjects, envelope, message.Subject)
		}
		captured[row.typ] = append(captured[row.typ], json.RawMessage(envelope.Payload))
		if index != 2 {
			continue
		}
		if summary := recordIssueKey + " step recorded: tester step 3 failed, back to step 1"; envelope.PayloadSummary != summary {
			t.Fatalf("the end's summary is %q, want %q", envelope.PayloadSummary, summary)
		}
		var run model.StepRecordedEventPayload
		if err := json.Unmarshal(published.Payload, &run); err != nil {
			t.Fatalf("decode the end's record: %v", err)
		}
		if run.ID != recordStepID || run.Issue != recordIssueKey || run.Result != "failed" || run.ReturnedTo == nil ||
			*run.ReturnedTo != 1 || run.Role != "tester" || run.Step != 3 || run.Attempt != 1 ||
			!slices.Contains(run.Changed, workflowstore.AttributeResult) || !slices.Contains(run.Changed, workflowstore.AttributeReturnedTo) {
			t.Fatalf("the end carries %+v, want run %s of %s: the tester's step 3, attempt 1, failed back to step 1", run, recordStepID, recordIssueKey)
		}
	}
	for _, fixture := range []struct{ name, typ string }{
		{"step-recorded.json", "step.recorded"},
		{"plan-recorded.json", "plan.recorded"},
	} {
		holdRecordFixture(t, fixture.name, captured[fixture.typ])
	}
}

// holdRecordFixture writes the events captured under -update to the record fixture name,
// indented, and otherwise requires the committed fixture to hold the same events but for each
// event's id and created_at.
func holdRecordFixture(t *testing.T, name string, captured []json.RawMessage) {
	t.Helper()
	path := filepath.Join(recordFixtures, name)
	if *update {
		written, err := json.MarshalIndent(captured, "", "  ")
		if err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}
		if err := os.WriteFile(path, append(written, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var want, got []map[string]any
	if err := json.Unmarshal(committed, &want); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	for _, event := range captured {
		var decoded map[string]any
		if err := json.Unmarshal(event, &decoded); err != nil {
			t.Fatalf("decode a captured event of %s: %v", name, err)
		}
		got = append(got, decoded)
	}
	for _, events := range [][]map[string]any{want, got} {
		for _, event := range events {
			delete(event, "id")
			delete(event, "created_at")
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the events published differ from %s but for their ids and times; rewrite it with -update:\ngot  %v\nwant %v", path, got, want)
	}
}

// A row no issue owns whose payload has a record's shape, naming an issue Dispatch holds, is no
// record unless its type is one of model.RecordEventTypes: the outbox reads it as every other
// ownerless row, and settles it with no destination and no back-off, so nothing reaches the
// record family.
func TestARecordShapedEventOfAnotherTypeIsNotARecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, recordIssueKey, nil)
	payload, err := json.Marshal(model.StepRecordedEventPayload{
		StepRecord: model.StepRecord{ID: recordStepID, Issue: recordIssueKey, Task: "default", Step: 3, Kind: "step", Role: "tester"},
		Changed:    []string{"issue"},
	})
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	var id int64
	if err := database.Pool.QueryRow(ctx, `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'result.recorded', '{"kind":"session","id":"legion-daemon:TT"}', $1, false)
		returning id`, payload).Scan(&id); err != nil {
		t.Fatalf("insert the ownerless row: %v", err)
	}
	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
	row := readEventRow(t, database, id)
	if row.publishedAt == nil || row.nextAttempt != nil || row.attempts != 0 || len(row.destinations) != 0 {
		t.Fatalf("the ownerless result.recorded has published_at %v, next_attempt_at %v, attempt_count %d and published_destinations %v, want it settled with no destination and no back-off",
			row.publishedAt, row.nextAttempt, row.attempts, row.destinations)
	}
	for _, item := range publisher.all() {
		if strings.HasPrefix(item.Topic, "notifications.dispatch.record.") {
			t.Fatalf("the outbox published %s, want nothing on the record family", item.Topic)
		}
	}
}

// A record row a batch holds in flight is read by no batch beside it: its lane key, the record
// lane prefix and its id, is one of the owners that batch took, and the read leaves it alone until
// the lane is given back, so the row is sent once.
func TestARecordRowInFlightIsNotReadTwice(t *testing.T) {
	t.Parallel()
	// A row never tried is read through readBatchSQL's fresh part, and a row already backed off
	// and due again through its retried part: each part leaves a row whose lane is in flight alone.
	for _, tc := range []struct {
		name      string
		backedOff bool
	}{
		{"a row never tried", false},
		{"a row backed off and due again", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, recordIssueKey, nil)
			recordWrite(t, answerRoute(t, database, broker), "/api/v1/issues/"+recordIssueKey+"/steps/"+recordStepID, map[string]any{
				"task": "default", "step": 3, "kind": "step", "role": "tester", "type": "testing", "generation": 1,
				"agent": "legion-tt-tt-1-tester", "started_at": time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC),
			})
			recorded := recordRowsOf(t, database, recordIssueKey)
			if len(recorded) != 1 {
				t.Fatalf("the start appended %d record events, want one", len(recorded))
			}
			id := recorded[0].id
			if tc.backedOff {
				if _, err := database.Pool.Exec(ctx,
					`update events set attempt_count = 1, next_attempt_at = now() - interval '1 second' where id = $1`, id); err != nil {
					t.Fatalf("back off record event %d: %v", id, err)
				}
			}
			deps := Deps{Store: database}
			deps.lanes = newLanes(func() {})
			readOf := func(name string) (pendingEvent, bool, bool) {
				t.Helper()
				pending, stopped, excluded, err := readBatch(ctx, deps)
				if err != nil || stopped {
					t.Fatalf("%s: stopped %v, %v", name, stopped, err)
				}
				for _, item := range pending {
					if item.event.ID == id {
						return item, true, excluded
					}
				}
				return pendingEvent{}, false, excluded
			}
			first, read, _ := readOf("the first batch's read")
			if !read || first.record == nil || *first.record != (recordIssue{key: recordIssueKey, project: "TT"}) ||
				first.owner != recordLanePrefix+strconv.FormatInt(id, 10) || first.event.IssueKey != nil || first.event.Project != "" {
				t.Fatalf("the first batch read record event %d as %+v (read %v), want it on its own lane %s%d, about %s of TT, with no issue key or project of its own",
					id, first, read, recordLanePrefix, id, recordIssueKey)
			}
			if tc.backedOff && (first.attempts != 1 || first.nextAttempt == nil) {
				t.Fatalf("the first batch read record event %d at attempt %d, next attempt %v, want the backed-off row at attempt 1",
					id, first.attempts, first.nextAttempt)
			}
			if _, again, excluded := readOf("the read beside it"); again || !excluded {
				t.Fatalf("a batch beside the one holding record event %d read it %v, excluded %v, want it left alone while its lane is in flight",
					id, again, excluded)
			}
			deps.lanes.release(first.owner)
			if _, back, _ := readOf("the read once the lane is back"); !back {
				t.Fatalf("record event %d was not read once its lane was given back", id)
			}
		})
	}
}

// A step.recorded's changed carries the names the store writes (workflowstore), which the outbox's
// module may not import, so stepSummary spells them itself: this holds its spelling to the store's.
func TestAStepSummaryReadsChangedAsTheStoreNamesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		changed []any
		want    string
	}{
		{[]any{workflowstore.AttributeResult, workflowstore.AttributeEndedAt, workflowstore.AttributeReturnedTo}, "tester step 3 failed, back to step 2"},
		{[]any{workflowstore.AttributeStartedAt}, "tester step 3 started"},
	} {
		payload := map[string]any{
			"role": "tester", "step": float64(3), "kind": workflowstore.StepKindStep,
			"result": workflowstore.ResultFailed, "returned_to": float64(2), "changed": tc.changed,
		}
		if got := stepSummary(payload); got != tc.want {
			t.Errorf("stepSummary of a write that changed %v = %q, want %q", tc.changed, got, tc.want)
		}
	}
}

// envelope builds no envelope for a record row whose type is no record type
// (model.RecordEventTypes), whatever readBatchSQL's join gave it: such a row would otherwise go out
// on the record family under a type no reader of it expects. A row of a record type is built, on
// its record subject.
func TestARecordRowOfAnotherTypeHasNoEnvelope(t *testing.T) {
	t.Parallel()
	record := &recordIssue{key: recordIssueKey, project: "TT"}
	actor := model.Actor{Kind: "session", ID: "legion-daemon:TT"}
	if item, err := envelope(model.Event{ID: 7, Type: "result.recorded", Actor: actor, Payload: map[string]any{"issue": recordIssueKey}}, "", record); err == nil {
		t.Fatalf("a record row of type result.recorded was built for %s, want no envelope", item.Topic)
	}
	item, err := envelope(model.Event{ID: 8, Type: model.StepRecordedEventType, Actor: actor, Payload: map[string]any{"issue": recordIssueKey}}, "", record)
	if want := contracts.DispatchRecordSubject("TT", recordIssueKey, model.StepRecordedEventType); err != nil || item.Topic != want {
		t.Fatalf("a step.recorded row was built for %q (%v), want %s", item.Topic, err, want)
	}
}
