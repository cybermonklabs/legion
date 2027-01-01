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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var update = flag.Bool("update", false, "rewrite the fixture of each test -run names rather than compare with it: packages/contracts/fixtures/dispatch-events/step-recorded.json and plan-recorded.json from the events TestAStepRecordedGoesOutQuietOnItsRecordSubjectAlone publishes with -tags testhooks, and task-dependency-wake.json from the wake TestTheTaskDependencyWakeIsTheExampleOfItsReaders makes, or packages/envoy/cmd/listener/testdata/dispatch-outbox-frames.json, with -tags testhooks, and the files of dispatch-kept-copies")

var recordFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-events")

const recordIssueKey = "TT-1"

// recordOrigin is the origin answerRoute's API serves (its ServerURL): the daemon's proofs name it.
const recordOrigin = "https://dispatch.example"

const recordDaemonToken = "record-daemon-token"

// recordDaemon is TT's Legion daemon, which writes the run's records with the secrets broker's
// token that proves its session, legion-daemon:TT: Dispatch takes a daemon's records from no other
// credential. caller holds the key the token is bound to.
type recordDaemon struct {
	handler http.Handler
	caller  *ciphertokentest.Caller
}

// recordRoute is answerRoute whose API takes recordDaemonToken, which a stand-in broker answers as
// the daemon's own token: session legion-daemon:TT, scope legion-status, the one project TT.
func recordRoute(t *testing.T, database *store.Store, broker *events.Broker) recordDaemon {
	t.Helper()
	caller := ciphertokentest.NewCaller(t)
	tokenBroker := ciphertokentest.NewStubBroker(t)
	tokenBroker.Says(recordDaemonToken, ciphertoken.Introspection{
		Active: true, Session: cipheroauth.LegionDaemonSessionPrefix + "TT", Person: "alice",
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"TT"},
		Scope: cipheroauth.ScopeLegionStatus, ClientID: cipheroauth.ExchangeClientID,
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), Thumbprint: caller.JKT(),
	})
	accountToken := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountToken, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's test account token: %v", err)
	}
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: tokenBroker.Server.URL,
		Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountToken),
		Origins:   []string{recordOrigin},
		Replay:    dpopreplay.NewDPoPProofs(database.Pool),
		Address:   auth.ForwardedAddress,
	})
	if err != nil {
		t.Fatalf("build the test broker token verifier: %v", err)
	}
	return recordDaemon{handler: apiRoute(t, database, broker, verifier), caller: caller}
}

func recordWrite(t *testing.T, daemon recordDaemon, path string, body map[string]any) {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": "legion-daemon:TT"}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the write of %s: %v", path, err)
	}
	request := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	signed := daemon.caller.Signed(t, http.MethodPut, recordOrigin+path, recordDaemonToken)
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	response := httptest.NewRecorder()
	daemon.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("write %s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
	}
}

const (
	recordPlanID = "3b2a1c0d-4e5f-4a6b-8c7d-8e9f0a1b2c3d"
	recordStepID = "7a1c0d2e-3b4f-4a5b-8c6d-7e8f9a0b1c2d"
)

type recordRow struct {
	id      int64
	typ     string
	issue   *string
	seq     int
	summary string
}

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

// The example is the wake as the outbox publishes it. delivery.test.ts of packages/envoy-client gives
// it to the reader of each session that follows the woken issue.
func TestTheTaskDependencyWakeIsTheExampleOfItsReaders(t *testing.T) {
	t.Parallel()
	source := contracts.Envelope{EventID: "dispatch-7001", Source: "dispatch", SourceEventID: "7001",
		DedupeKey: "dispatch-7001", IssuedAt: 1798600000000, TraceID: "trace-7001"}
	wake, err := taskDependentDestination(source, 7001, taskDependentIssue{project: "TT", issue: recordIssueKey})
	if err != nil {
		t.Fatal(err)
	}
	published, err := json.MarshalIndent(wake.envelope, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(recordFixtures, "task-dependency-wake.json")
	if *update {
		if err := os.WriteFile(path, append(published, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	example, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(example), published) {
		t.Fatalf("the outbox publishes\n%s\nand the example of its readers is\n%s\nrewrite it with -update", published, example)
	}
}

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

func TestARecordRowInFlightIsNotReadTwice(t *testing.T) {
	t.Parallel()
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
			recordWrite(t, recordRoute(t, database, broker), "/api/v1/issues/"+recordIssueKey+"/steps/"+recordStepID, map[string]any{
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
					`update event_delivery_state set attempt_count = 1, next_attempt_at = now() - interval '1 second' where id = $1`, id); err != nil {
					t.Fatalf("back off record event %d: %v", id, err)
				}
			}
			deps := Deps{Store: database}
			deps.lanes = newLanes(func() {})
			holder := holding(t, deps).instance
			readOf := func(name string) (pendingEvent, bool, bool) {
				t.Helper()
				pending, stopped, excluded, err := readBatch(ctx, deps, holder)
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

// A plan.recorded that no issue owns wakes the issue its payload names, with one wake that carries
// the record's own event id. An event that issue owns, read in the same batch, wakes the issue's
// dependents but never the issue itself, though the batch's dependency read answers that issue as
// a target of the record beside it (readTaskDependentIssues, resolveDestinations).
func TestAPlanRecordWakesItsIssueAndTheIssuesOwnEventBesideItDoesNot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, recordIssueKey, nil)
	actor := model.Actor{Kind: "session", ID: "legion-daemon:TT"}
	written := appendEvents(t, database, broker,
		model.Event{Type: model.PlanRecordedEventType, Actor: actor, Payload: model.PlanRecordedEventPayload{
			PlanRecord: model.PlanRecord{ID: recordPlanID, Issue: recordIssueKey, Generation: 1, Source: "default",
				Tasks: []model.PlanTask{{ID: "default", Steps: []string{"implement"}}}},
			Changed: []string{"issue", "generation", "source", "tasks"},
		}},
		model.Event{IssueKey: new(recordIssueKey), Type: report.TaskChangedEvent, Actor: actor, Payload: report.TaskChanged{Task: "default"}},
	)
	plan, owned := written[0], written[1]
	if plan.IssueKey != nil || owned.IssueKey == nil || *owned.IssueKey != recordIssueKey {
		t.Fatalf("appended %+v and %+v, want a plan record no issue owns and an event %s owns", plan, owned, recordIssueKey)
	}
	deps := Deps{Store: database}
	deps.lanes = newLanes(func() {})
	pending, stopped, _, err := readBatch(ctx, deps, holding(t, deps).instance)
	if err != nil || stopped {
		t.Fatalf("read the batch: stopped %v, %v", stopped, err)
	}
	batch := make(map[int64]*batchEvent, len(pending))
	read := make([]*batchEvent, 0, len(pending))
	var ids []int64
	for _, item := range pending {
		event := &batchEvent{pendingEvent: item}
		batch[item.event.ID] = event
		read = append(read, event)
		ids = append(ids, item.event.ID)
	}
	if batch[plan.ID] == nil || batch[owned.ID] == nil {
		t.Fatalf("the batch read events %v, want plan record %d and event %d in the one batch", ids, plan.ID, owned.ID)
	}
	if err := resolveDestinations(ctx, deps, read); err != nil {
		t.Fatalf("resolve the batch's destinations: %v", err)
	}
	wake := contracts.DispatchIssueSubject("TT", recordIssueKey, report.TaskDependencyChangedEvent)
	wakesOf := func(event *batchEvent) []contracts.Envelope {
		t.Helper()
		if event.resolveErr != nil || len(event.destinationsOf) == 0 {
			t.Fatalf("event %d resolved to %d destinations with %v, want its destinations whole",
				event.event.ID, len(event.destinationsOf), event.resolveErr)
		}
		var wakes []contracts.Envelope
		for _, to := range event.destinationsOf {
			if to.subject != wake {
				continue
			}
			if to.envelope == nil {
				t.Fatalf("event %d has a wake on %s with no envelope", event.event.ID, wake)
			}
			wakes = append(wakes, *to.envelope)
		}
		return wakes
	}
	eventID := "dispatch-" + strconv.FormatInt(plan.ID, 10)
	planWakes := wakesOf(batch[plan.ID])
	if len(planWakes) != 1 || planWakes[0].Topic != wake || planWakes[0].EventID != eventID ||
		planWakes[0].SourceEventID != strconv.FormatInt(plan.ID, 10) || planWakes[0].DedupeKey != eventID+":dependency:"+recordIssueKey {
		t.Fatalf("plan record %d has wakes %+v, want one on %s from %s, deduplicated as %s:dependency:%s",
			plan.ID, planWakes, wake, eventID, eventID, recordIssueKey)
	}
	var carried report.TaskDependencyWake
	if err := json.Unmarshal([]byte(planWakes[0].Payload), &carried); err != nil ||
		carried != report.NewTaskDependencyWake(plan.ID, recordIssueKey, "TT") {
		t.Fatalf("plan record %d's wake carries %+v (%v), want plan record %d waking %s of TT", plan.ID, carried, err, plan.ID, recordIssueKey)
	}
	if woke := wakesOf(batch[owned.ID]); len(woke) != 0 {
		t.Fatalf("event %d, which %s owns, wakes %s itself: %+v", owned.ID, recordIssueKey, recordIssueKey, woke)
	}
}

func TestAStepSummaryReadsChangedAsTheStoreNamesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		changed []string
		want    string
	}{
		{[]string{workflowstore.AttributeResult, workflowstore.AttributeEndedAt, workflowstore.AttributeReturnedTo}, "tester step 3 failed, back to step 2"},
		{[]string{workflowstore.AttributeStartedAt}, "tester step 3 started"},
	} {
		step := model.StepRecordedEventPayload{
			StepRecord: model.StepRecord{Role: "tester", Step: 3, Kind: workflowstore.StepKindStep, Result: workflowstore.ResultFailed, ReturnedTo: new(2)},
			Changed:    tc.changed,
		}
		if got := stepSummary(step); got != tc.want {
			t.Errorf("stepSummary of a write that changed %v = %q, want %q", tc.changed, got, tc.want)
		}
	}
}

func TestARecordRowOfAnotherTypeHasNoEnvelope(t *testing.T) {
	t.Parallel()
	record := &recordIssue{key: recordIssueKey, project: "TT"}
	actor := model.Actor{Kind: "session", ID: "legion-daemon:TT"}
	if item, err := envelope(model.Event{ID: 7, Type: "result.recorded", Actor: actor, Payload: model.CheckResultEventPayload{Issue: recordIssueKey}}, "", record); err == nil {
		t.Fatalf("a record row of type result.recorded was built for %s, want no envelope", item.Topic)
	}
	item, err := envelope(model.Event{ID: 8, Type: model.StepRecordedEventType, Actor: actor, Payload: model.StepRecordedEventPayload{StepRecord: model.StepRecord{Issue: recordIssueKey}}}, "", record)
	if want := contracts.DispatchRecordSubject("TT", recordIssueKey, model.StepRecordedEventType); err != nil || item.Topic != want {
		t.Fatalf("a step.recorded row was built for %q (%v), want %s", item.Topic, err, want)
	}
}
