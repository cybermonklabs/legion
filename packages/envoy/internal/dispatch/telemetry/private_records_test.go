package telemetry_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const privateRecordsVersion = 20261226033946
const privateRecordPublicationsVersion = 20261226230000

func TestPrivateRecordsReachTheUpgradedEventStore(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	oldConfig := nats.ConsumerConfig{
		Durable: bus.ClickHouseDurable,
		FilterSubjects: []string{
			"notifications.dispatch.>", "notifications.legion.*.state", "notifications.legion.*.worker",
			"notifications.github.>", "notifications.envoy.refused_message_end.>", contracts.GithubRateTopicPrefix + ">",
		},
		AckPolicy:     nats.AckExplicitPolicy,
		DeliverPolicy: nats.DeliverAllPolicy,
		ReplayPolicy:  nats.ReplayInstantPolicy,
		MaxDeliver:    -1,
		MaxAckPending: 10000,
		AckWait:       60 * time.Second,
	}
	if _, err := store.JS.UpdateConsumer(bus.Stream, &oldConfig); err != nil {
		t.Fatalf("install the previous release's durable before it reads any message: %v", err)
	}
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), privateRecordsVersion); err != nil {
		t.Fatalf("make the previous release's schema: %v", err)
	}
	store.GrantReaders(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "AA", Visibility: model.ProjectPublic, EventID: 1},
		{Project: "BB", Visibility: model.ProjectPublic, EventID: 2},
	}); err != nil {
		t.Fatal(err)
	}
	tableShape := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, "SELECT name, type FROM system.columns WHERE database = 'events' AND table = 'dispatch_records' ORDER BY position") + "\n" +
			store.Query(t, telemetrytest.Admin, "SELECT sorting_key FROM system.tables WHERE database = 'events' AND name = 'dispatch_records'")
	}
	shapeBefore := tableShape()
	publicShapeBefore := store.Query(t, telemetrytest.Admin, "SELECT name, type FROM system.columns WHERE database = 'events' AND table = 'dispatch_records_public' ORDER BY position")
	securityBefore := store.Query(t, telemetrytest.Admin, "SELECT extract(create_table_query, 'DEFINER = [^ ]+ SQL SECURITY [A-Z]+') FROM system.tables WHERE database = 'events' AND name = 'dispatch_records_mv'")
	publicSecurityBefore := store.Query(t, telemetrytest.Admin, "SELECT extract(create_table_query, 'DEFINER = [^ ]+ SQL SECURITY [A-Z]+') FROM system.tables WHERE database = 'events' AND name = 'dispatch_records_public'")
	if securityBefore == "" {
		t.Fatal("the old materialized view names no definer and security mode")
	}
	publish := func(message telemetrytest.Message) {
		t.Helper()
		if _, err := store.JS.Publish(message.Subject, message.Data); err != nil {
			t.Fatalf("publish %s: %v", message.Subject, err)
		}
	}
	assertIDs := func(login telemetry.Login, table, where, want string) {
		t.Helper()
		if got := store.Query(t, login, "SELECT arraySort(groupUniqArray(event_id)) FROM events."+table+" WHERE "+where); got != want {
			t.Errorf("%s as %s (%s) holds event IDs %s, want %s", table, login.User, where, got, want)
		}
	}
	store.StartReader(t)
	publish(privateRecordMessage(t, "plan-recorded.json", "AA", 1001, false))
	publish(privateRecordMessage(t, "plan-recorded.json", "BB", 1004, false))
	store.Settle(t)
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'AA'", "[1001]")
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[1004]")
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT project_key FROM events.public_projects WHERE project_key = 'BB'"); got != "BB" {
		t.Fatalf("control: the existing project's public snapshot is %q, want BB", got)
	}

	publish(privateRecordMessage(t, "plan-recorded.json", "BB", 1101, true))
	publish(privateRecordMessage(t, "step-recorded.json", "AA", 1002, false))
	store.Settle(t)
	assertIDs(telemetrytest.Admin, "dispatch_records", "project = 'BB'", "[1004]")
	if got := count(t, store, "SELECT count() FROM events.bus WHERE JSONExtractString(body, 'source_event_id') = '1101'"); got != 0 {
		t.Fatalf("control: the old durable delivered %d private records", got)
	}
	store.StopReader(t)
	owner, err := bus.Connect([]string{store.NATSURL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	before, err := store.JS.ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.MigrateClickHousePrivateRecordFilter(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := store.JS.ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Consumer < before.AckFloor.Consumer || after.AckFloor.Stream < before.AckFloor.Stream {
		t.Fatalf("durable migration replaced its identity or moved its floor back: before %+v, after %+v", before, after)
	}
	for _, filter := range oldConfig.FilterSubjects {
		if !slices.Contains(after.Config.FilterSubjects, filter) {
			t.Errorf("durable migration lost old filter %s: %v", filter, after.Config.FilterSubjects)
		}
	}
	store.StartReader(t)
	publish(privateRecordMessage(t, "plan-recorded.json", "BB", 1102, true))
	publish(privateRecordMessage(t, "plan-recorded.json", "AA", 1003, false))
	store.Settle(t)
	if got := count(t, store, "SELECT uniqExact(JSONExtractString(body, 'source_event_id')) FROM events.bus WHERE JSONExtractString(body, 'source_event_id') = '1102'"); got != 1 {
		t.Errorf("control: the upgraded durable delivered %d private records, want one", got)
	}
	assertIDs(telemetrytest.Admin, "dispatch_records", "project = 'BB'", "[1004]")
	store.StopReader(t)

	if applied := store.MigrateSchema(t); !slices.Equal(applied, []int{privateRecordsVersion, privateRecordPublicationsVersion}) {
		t.Fatalf("the upgrade applied %v, want [%d %d]", applied, privateRecordsVersion, privateRecordPublicationsVersion)
	}
	if applied := store.MigrateSchema(t); len(applied) != 0 {
		t.Fatalf("the repeated schema migration applied %v", applied)
	}
	if got := tableShape(); got != shapeBefore {
		t.Fatalf("migration changed the typed columns or key: before %s, after %s", shapeBefore, got)
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT name, type FROM system.columns WHERE database = 'events' AND table = 'dispatch_records_public' ORDER BY position"); got != publicShapeBefore {
		t.Fatalf("migration changed the public columns: before %s, after %s", publicShapeBefore, got)
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT extract(create_table_query, 'DEFINER = [^ ]+ SQL SECURITY [A-Z]+') FROM system.tables WHERE database = 'events' AND name = 'dispatch_records_mv'"); got != securityBefore {
		t.Fatalf("migration changed SQL security: before %s, after %s", securityBefore, got)
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT extract(create_table_query, 'DEFINER = [^ ]+ SQL SECURITY [A-Z]+') FROM system.tables WHERE database = 'events' AND name = 'dispatch_records_public'"); got != publicSecurityBefore {
		t.Fatalf("migration changed public SQL security: before %s, after %s", publicSecurityBefore, got)
	}
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'AA'", "[1001,1002,1003]")
	store.StartReader(t)
	var accepted []telemetrytest.Message
	for _, row := range []struct {
		project string
		id      int64
		fixture string
		private bool
	}{
		{"AA", 2001, "plan-recorded.json", false}, {"AA", 2002, "step-recorded.json", false},
		{"BB", 3001, "plan-recorded.json", true}, {"BB", 3002, "step-recorded.json", true},
		{"CC", 5001, "plan-recorded.json", true},
	} {
		message := privateRecordMessage(t, row.fixture, row.project, row.id, row.private)
		accepted = append(accepted, message)
		publish(message)
		publish(message)
	}
	for i, subject := range []string{
		"private.AA.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.B.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.B.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-2.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.step.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded.extra",
	} {
		message := privateRecordMessage(t, "plan-recorded.json", "BB", int64(4001+i), true)
		message.Subject = subject
		publish(message)
	}
	carriedMismatch := privateRecordMessage(t, "plan-recorded.json", "AA", 4010, true)
	carriedMismatch.Subject = "private.BB.notifications.dispatch.record.BB.AA-1.plan.recorded"
	publish(carriedMismatch)
	store.Settle(t)
	assertIDs(telemetrytest.DispatchReader, "dispatch_records", "project = 'BB'", "[1004,3001,3002]")
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'AA'", "[1001,1002,1003,2001,2002]")
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT project_key FROM events.public_projects WHERE project_key = 'BB'"); got != "BB" {
		t.Fatalf("control: private ingress changed the contradictory public snapshot to %q", got)
	}
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[1004]")
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'CC'", "[]")
	assertIDs(telemetrytest.Admin, "dispatch_records", "event_id >= 4000 AND event_id < 5000", "[]")
	assertIDs(telemetrytest.Admin, "dispatch_records", "project = 'CC'", "[5001]")
	if got := count(t, store, "SELECT count() FROM events.bus WHERE toUInt64OrZero(JSONExtractString(body, 'source_event_id')) >= 4000 AND toUInt64OrZero(JSONExtractString(body, 'source_event_id')) < 5000"); got != 7 {
		t.Errorf("the reader delivered %d malformed controls to the raw bus, want all seven", got)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT arraySort(groupUniqArray(kind)) FROM events.issue_events WHERE project = 'BB' AND issue_key = 'BB-1' AND source = 'record'"); got != "['plan.recorded','step.recorded']" {
		t.Errorf("the record-driven issue events contain %s", got)
	}
	if got := count(t, store, "SELECT count() FROM events.timeline_changes WHERE project = 'BB' AND issue_key = 'BB-1'"); got == 0 {
		t.Error("the private records marked no timeline input changed")
	}
	for _, message := range accepted {
		assertPrivateRecordProjection(t, store, message)
	}
	current := []telemetry.Visibility{{Project: "BB", Visibility: model.ProjectPublic, EventID: 2}}
	read := func(context.Context) ([]telemetry.Visibility, error) { return current, nil }
	snapshot := telemetry.Run(t.Context(), telemetry.Config{URL: store.URL, Schema: telemetrytest.Schema},
		func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }, read, clock.Real(), time.Millisecond)
	if snapshot == nil {
		t.Fatal("boot returned no visibility snapshot")
	}
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[1004]")
	delayedPlan := privateRecordMessage(t, "plan-recorded.json", "BB", 3101, true)
	delayedStep := privateRecordMessage(t, "step-recorded.json", "BB", 3102, true)
	if _, err := snapshot.Refresh(t.Context(), func(context.Context) ([]telemetry.Visibility, error) {
		stale := slices.Clone(current)
		publish(delayedPlan)
		publish(delayedStep)
		store.Settle(t)
		stale[0].Repositories = []string{"example/changed"}
		return stale, nil
	}); err != nil {
		t.Fatalf("store a delayed old-public observation: %v", err)
	}
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[1004,3001,3002]")
	assertIDs(telemetrytest.DispatchReader, "dispatch_records", "event_id IN (3101,3102)", "[3101,3102]")
	refresh := func() {
		t.Helper()
		store.AwaitLaterVisibilityWrite(t)
		if _, err := snapshot.Refresh(t.Context(), read); err != nil {
			t.Fatalf("refresh visibility and exact record proofs: %v", err)
		}
	}
	current[0].Visibility = model.ProjectPrivate
	refresh()
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[]")
	current[0].Visibility = model.ProjectPublic
	refresh()
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[1004,3001,3002]")
	refresh()
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[1004,3001,3002,3101,3102]")
	if got := store.Query(t, telemetrytest.Schema, "SELECT groupUniqArray(event_id) FROM events.project_visibility WHERE project_key = 'BB'"); got != "[2]" {
		t.Fatalf("SQL-only reopening changed visibility event IDs: %s", got)
	}
	reopened := privateRecordMessage(t, "step-recorded.json", "BB", 3201, false)
	publish(reopened)
	privatePlan := privateRecordMessage(t, "plan-recorded.json", "BB", 3301, true)
	privateStep := privateRecordMessage(t, "step-recorded.json", "BB", 3302, true)
	publish(privatePlan)
	publish(privateStep)
	store.Settle(t)
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT project_key FROM events.public_projects WHERE project_key = 'BB'"); got != "BB" {
		t.Fatalf("control: the reopened project's snapshot is %q, want BB", got)
	}
	assertIDs(telemetrytest.DispatchReader, "dispatch_records", "project = 'BB'", "[1004,3001,3002,3101,3102,3201,3301,3302]")
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[1004,3001,3002,3101,3102,3201]")
	for _, message := range []telemetrytest.Message{delayedPlan, delayedStep, reopened, privatePlan, privateStep} {
		assertPrivateRecordProjection(t, store, message)
	}
	for _, login := range []telemetry.Login{telemetrytest.Reader, telemetrytest.DispatchReader} {
		if _, err := store.Client(login).Query(t.Context(), "SELECT count() FROM events.dispatch_record_publications"); !telemetry.IsCode(err, accessDenied) {
			t.Errorf("%s reading exact record proofs: %v, want ACCESS_DENIED", login.User, err)
		}
	}
	badCapture := telemetry.Login{User: "record_capture_refused", Password: "test"}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := store.Client(telemetrytest.Admin).Exec(ctx, "DROP USER IF EXISTS record_capture_refused, record_proof_refused"); err != nil {
			t.Errorf("remove proof failure fixture logins: %v", err)
		}
	})
	for _, statement := range []string{
		"CREATE USER " + badCapture.User + " IDENTIFIED WITH sha256_password BY 'test'",
		"GRANT INSERT ON events.project_visibility TO " + badCapture.User,
	} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	captureSnapshot := telemetry.NewSnapshotForTest(store.Client(badCapture), current)
	current[0].Visibility = model.ProjectPrivate
	store.AwaitLaterVisibilityWrite(t)
	if _, err := captureSnapshot.Refresh(t.Context(), read); !telemetry.IsCode(err, accessDenied) {
		t.Fatalf("refused capture reported %v, want ACCESS_DENIED after storing visibility", err)
	}
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[]")
	setPublic := func() {
		t.Helper()
		current[0].Visibility = model.ProjectPublic
		store.AwaitLaterVisibilityWrite(t)
		if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), current); err != nil {
			t.Fatal(err)
		}
		if got := store.Query(t, telemetrytest.DispatchReader, "SELECT project_key FROM events.public_projects WHERE project_key = 'BB'"); got != "BB" {
			t.Fatalf("closure control requires BB public before the failed pass, got %q", got)
		}
	}
	setPublic()
	withoutProofWrite := telemetry.Login{User: "record_proof_refused", Password: "test"}
	for _, statement := range []string{
		"CREATE USER " + withoutProofWrite.User + " IDENTIFIED WITH sha256_password BY 'test'",
		"GRANT SELECT ON events.dispatch_records TO " + withoutProofWrite.User,
		"GRANT SELECT ON events.dispatch_record_publications TO " + withoutProofWrite.User,
		"GRANT INSERT ON events.project_visibility TO " + withoutProofWrite.User,
	} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	var proofFailureMessages []telemetrytest.Message
	for _, row := range []struct {
		project string
		id      int64
	}{
		{"BB", 3501}, {"AA", 3502},
	} {
		message := privateRecordMessage(t, "plan-recorded.json", row.project, row.id, true)
		proofFailureMessages = append(proofFailureMessages, message)
		publish(message)
	}
	store.Settle(t)
	proofCurrent := []telemetry.Visibility{
		{Project: "AA", Visibility: model.ProjectPublic, EventID: 1},
		{Project: "BB", Visibility: model.ProjectPublic, EventID: 2},
	}
	proofSnapshot := telemetry.NewSnapshotForTest(store.Client(withoutProofWrite), proofCurrent)
	proofCurrent[1].Visibility = model.ProjectPrivate
	store.AwaitLaterVisibilityWrite(t)
	if _, err := proofSnapshot.Refresh(t.Context(), func(context.Context) ([]telemetry.Visibility, error) { return proofCurrent, nil }); !telemetry.IsCode(err, accessDenied) {
		t.Fatalf("refused AA proof while closing BB reported %v, want ACCESS_DENIED", err)
	}
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[]")
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "event_id = 3502", "[]")
	assertIDs(telemetrytest.DispatchReader, "dispatch_records", "event_id IN (3501,3502)", "[3501,3502]")
	setPublic()
	batchCurrent := []telemetry.Visibility{
		{Project: "AA", Visibility: model.ProjectPublic, EventID: 1},
		{Project: "BB", Visibility: model.ProjectPublic, EventID: 2},
	}
	batchSnapshot := telemetry.NewSnapshotForTest(store.Client(telemetrytest.Schema), batchCurrent)
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), `INSERT INTO events.dispatch_records
SELECT 6000 + n.number, r.type, r.project, r.issue_key, r.actor_kind, r.actor_id, r.issued_at, r.payload, r.subject, r.project_key, r.owner, r.parties, now64(3, 'UTC')
FROM (SELECT * FROM events.dispatch_records FINAL WHERE event_id = 3502) AS r CROSS JOIN numbers(1001) AS n`); err != nil {
		t.Fatalf("seed an over-full exact capture batch beside the real-reader controls: %v", err)
	}
	publish(privateRecordMessage(t, "step-recorded.json", "BB", 8001, true))
	store.Settle(t)
	store.AwaitLaterVisibilityWrite(t)
	if _, err := batchSnapshot.Refresh(t.Context(), func(context.Context) ([]telemetry.Visibility, error) { return batchCurrent, nil }); err != nil {
		t.Fatalf("capture independent project batches: %v", err)
	}
	if got := count(t, store, "SELECT uniqExact(event_id) FROM events.dispatch_records_public WHERE project = 'AA' AND event_id BETWEEN 6000 AND 7000"); got != 999 {
		t.Fatalf("first AA capture released %d new rows, want 999 beside its earlier pending row", got)
	}
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "event_id = 8001", "[8001]")
	if _, err := batchSnapshot.Refresh(t.Context(), func(context.Context) ([]telemetry.Visibility, error) { return batchCurrent, nil }); err != nil {
		t.Fatalf("drain the unchanged source observation's next exact batch: %v", err)
	}
	if got := count(t, store, "SELECT uniqExact(event_id) FROM events.dispatch_records_public WHERE project = 'AA' AND event_id BETWEEN 6000 AND 7000"); got != 1001 {
		t.Fatalf("unchanged AA capture released %d rows, want all 1001", got)
	}
	for _, message := range proofFailureMessages {
		assertPrivateRecordProjection(t, store, message)
	}
}

func privateRecordMessage(t *testing.T, fixture, project string, id int64, private bool) telemetrytest.Message {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(recordFixtures, fixture))
	if err != nil {
		t.Fatal(err)
	}
	var events []model.Event
	if err := json.Unmarshal(data, &events); err != nil || len(events) == 0 {
		t.Fatalf("read producer fixture %s: %v", fixture, err)
	}
	event := events[0]
	event.ID, event.Project = id, project
	issue := project + "-1"
	event.IssueKey = &issue
	payload, ok := event.Payload.(map[string]any)
	if !ok {
		t.Fatalf("producer fixture %s carries no object payload", fixture)
	}
	payload["issue"] = issue
	item, subjects, err := outbox.Envelope(event, "")
	if err != nil || len(subjects) != 1 {
		t.Fatalf("encode producer record %d: %v, subjects %v", id, err, subjects)
	}
	if private {
		item.Topic = contracts.PrivateSubject(project, item.Topic)
	}
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Message{Subject: item.Topic, Data: body}
}

func assertPrivateRecordProjection(t *testing.T, store *telemetrytest.Store, message telemetrytest.Message) {
	t.Helper()
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	var event model.Event
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := store.Client(telemetrytest.Admin).Query(t.Context(), fmt.Sprintf("SELECT toString(event_id) AS id, type, project, issue_key, actor_kind, actor_id, toString(toUnixTimestamp64Milli(issued_at)) AS issued_ms, payload, subject, project_key, owner, parties FROM events.dispatch_records FINAL WHERE event_id = %d FORMAT JSONEachRow", event.ID))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		EventID    uint64   `json:"id,string"`
		Type       string   `json:"type"`
		Project    string   `json:"project"`
		Issue      string   `json:"issue_key"`
		ActorKind  string   `json:"actor_kind"`
		ActorID    string   `json:"actor_id"`
		IssuedAt   int64    `json:"issued_ms,string"`
		Payload    string   `json:"payload"`
		Subject    string   `json:"subject"`
		ProjectKey string   `json:"project_key"`
		Owner      string   `json:"owner"`
		Parties    []string `json:"parties"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(answer)), &got); err != nil {
		t.Fatalf("read projected event %d from %s: %v", event.ID, answer, err)
	}
	var gotPayload any
	if err := json.Unmarshal([]byte(got.Payload), &gotPayload); err != nil {
		t.Fatal(err)
	}
	if got.EventID != uint64(event.ID) || got.Type != event.Type || got.Project != event.Project || got.Issue != *event.IssueKey ||
		got.ActorKind != event.Actor.Kind || got.ActorID != event.Actor.ID || got.IssuedAt != envelope.IssuedAt ||
		!reflect.DeepEqual(gotPayload, event.Payload) || got.Subject != message.Subject || got.ProjectKey != event.Project || got.Owner != "" || len(got.Parties) != 0 {
		t.Errorf("event %d projection lost producer fields or physical subject: %+v; producer payload %s", event.ID, got, payload)
	}
}
