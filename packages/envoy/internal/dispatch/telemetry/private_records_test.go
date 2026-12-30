package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const privateRecordsVersion = 20261228110100
const privateRecordDerivativesVersion = 20261228110200
const privateRecordsAdmittedVersion = 20261228110300
const stageVisitRepairsVersion = 20261227063300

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
		{Project: "EE", Visibility: model.ProjectPublic, EventID: 3},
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

	beforeTheFilter := privateRecordMessage(t, "plan-recorded.json", "EE", 9001, true)
	beforeTheSchema := privateRecordMessage(t, "step-recorded.json", "EE", 9002, true)
	queued := []telemetrytest.Message{
		privateRecordMessage(t, "plan-recorded.json", "EE", 9003, true),
		privateRecordMessage(t, "step-recorded.json", "EE", 9004, true),
	}
	bustest.CarryPrivateRecords(t, store.JS)
	publish(privateRecordMessage(t, "plan-recorded.json", "BB", 1101, true))
	skipped, err := store.JS.Publish(beforeTheFilter.Subject, beforeTheFilter.Data)
	if err != nil {
		t.Fatal(err)
	}
	publish(privateRecordMessage(t, "step-recorded.json", "AA", 1002, false))
	store.Settle(t)
	assertIDs(telemetrytest.Admin, "dispatch_records", "project = 'BB'", "[1004]")
	if got := count(t, store, "SELECT count() FROM events.bus WHERE JSONExtractString(body, 'source_event_id') = '1101'"); got != 0 {
		t.Fatalf("control: the old durable delivered %d private records", got)
	}
	store.StopReader(t)
	readPrivateRecords(t, store)
	store.StartReader(t)
	publish(privateRecordMessage(t, "plan-recorded.json", "BB", 1102, true))
	publish(beforeTheSchema)
	publish(privateRecordMessage(t, "plan-recorded.json", "AA", 1003, false))
	store.Settle(t)
	if got := count(t, store, "SELECT uniqExact(JSONExtractString(body, 'source_event_id')) FROM events.bus WHERE JSONExtractString(body, 'source_event_id') = '1102'"); got != 1 {
		t.Errorf("control: the upgraded durable delivered %d private records, want one", got)
	}
	assertIDs(telemetrytest.Admin, "dispatch_records", "project = 'BB'", "[1004]")
	store.StopReader(t)
	for _, message := range queued {
		publish(message)
	}

	store.MigrateSchema(t)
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
	store.Settle(t)
	assertIDs(telemetrytest.DispatchReader, "dispatch_records", "project = 'EE'", "[9003,9004]")
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'EE'", "[]")
	if held, err := store.JS.GetMsg(bus.Stream, skipped.Sequence); err != nil || !bytes.Equal(held.Data, beforeTheFilter.Data) {
		t.Errorf("the stream lost the record that the earlier durable did not take: %v", err)
	}
	if got := count(t, store, "SELECT count() FROM events.bus WHERE JSONExtractString(body, 'source_event_id') = '9002'"); got != 1 {
		t.Errorf("the raw bus holds %d copies of the record read under the earlier schema, want one", got)
	}
	accepted := append(slices.Clone(queued), beforeTheFilter, beforeTheSchema)
	for _, message := range accepted {
		publish(message)
	}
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
	assertIDs(telemetrytest.DispatchReader, "dispatch_records", "project = 'EE'", "[9001,9002,9003,9004]")
	if got := count(t, store, "SELECT count() FROM events.dispatch_records FINAL WHERE project = 'EE'"); got != 4 {
		t.Errorf("EE's records from before and during the upgrade, each sent again after it, are %d rows, want four", got)
	}
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'EE'", "[]")
	if got := count(t, store, "SELECT count() FROM events.bus WHERE toUInt64OrZero(JSONExtractString(body, 'source_event_id')) >= 4000 AND toUInt64OrZero(JSONExtractString(body, 'source_event_id')) < 5000"); got != 7 {
		t.Errorf("the reader delivered %d malformed controls to the raw bus, want all seven", got)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT arraySort(groupUniqArray(kind)) FROM events.issue_events WHERE project = 'BB' AND issue_key = 'BB-1' AND source = 'record'"); got != "['plan.recorded','step.recorded']" {
		t.Errorf("the record-driven issue events contain %s", got)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT arraySort(groupUniqArray(ref)) FROM events.issue_events_public WHERE project = 'BB' AND issue_key = 'BB-1' AND source = 'record'"); got != "['1004']" {
		t.Errorf("issue_events_public disclosed an unproved private record beside BB's canonical public record: got %s, want ['1004']", got)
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
		telemetry.Unlocked, read, clock.Real(), time.Millisecond)
	if snapshot == nil {
		t.Fatal("boot returned no visibility snapshot")
	}
	snapshot.AllowSlowStore()
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'BB'", "[1004]")
	delayedPlan := privateRecordMessage(t, "plan-recorded.json", "BB", 3101, true)
	delayedStep := privateRecordMessage(t, "step-recorded.json", "BB", 3102, true)
	if _, err := snapshot.Update(t.Context(), func(context.Context) ([]telemetry.Visibility, error) {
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
		if _, err := snapshot.Update(t.Context(), read); err != nil {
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
		"GRANT SELECT, INSERT ON events.project_visibility TO " + badCapture.User,
		"GRANT SELECT ON events.public_projects TO " + badCapture.User,
	} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	captureSnapshot := telemetry.NewSnapshotForTest(store.Client(badCapture), current)
	current[0].Visibility = model.ProjectPrivate
	store.AwaitLaterVisibilityWrite(t)
	if _, err := captureSnapshot.Update(t.Context(), read); !telemetry.IsCode(err, accessDenied) {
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
		"GRANT INSERT ON events.timeline_changes TO " + withoutProofWrite.User,
		"GRANT SELECT, INSERT ON events.project_visibility TO " + withoutProofWrite.User,
		"GRANT SELECT ON events.public_projects TO " + withoutProofWrite.User,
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
	if _, err := proofSnapshot.Update(t.Context(), func(context.Context) ([]telemetry.Visibility, error) { return proofCurrent, nil }); !telemetry.IsCode(err, accessDenied) || !strings.Contains(err.Error(), "ON events.dispatch_record_publications") {
		t.Fatalf("refused AA proof while closing BB reported %v, want ACCESS_DENIED on events.dispatch_record_publications", err)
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
	if _, err := batchSnapshot.Update(t.Context(), func(context.Context) ([]telemetry.Visibility, error) { return batchCurrent, nil }); err != nil {
		t.Fatalf("capture independent project batches: %v", err)
	}
	if got := count(t, store, "SELECT uniqExact(event_id) FROM events.dispatch_records_public WHERE project = 'AA' AND event_id BETWEEN 6000 AND 7000"); got != 999 {
		t.Fatalf("first AA capture released %d new rows, want 999 beside its earlier pending row", got)
	}
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "event_id = 8001", "[8001]")
	if _, err := batchSnapshot.Update(t.Context(), func(context.Context) ([]telemetry.Visibility, error) { return batchCurrent, nil }); err != nil {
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

func TestPrivateRecordPublicDerivativesUpgrade(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), privateRecordsVersion); err != nil {
		t.Fatalf("make the schema of the release before private records: %v", err)
	}
	store.GrantReaders(t)
	store.StartReader(t)
	seedPrivateRecordPublicDerivatives(t, store, privateRecordDerivativeCases)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	private, canonical := privateRecordDerivativeCases[0], privateRecordDerivativeCases[1]
	assertCanonicalDerivativeAuthorized(t, store, private)
	assertCanonicalDerivativeAuthorized(t, store, canonical)
	clearTimelineChanges(t, store)
	const through = "SELECT max(through) FROM events.issue_timeline_rows"
	throughBefore := store.Query(t, telemetrytest.Admin, through)
	unmarked := func(want int) {
		t.Helper()
		for _, table := range []string{"issue_timeline_rows", "visit_segment_rows"} {
			if got := count(t, store, "SELECT count() FROM events."+table+" FINAL WHERE project = 'TL' AND NOT public_ready"); got != want {
				t.Errorf("events.%s holds %d rows without the mark, want %d", table, got, want)
			}
		}
	}

	migrateThrough(t, store, privateRecordDerivativesVersion)
	publishDerivative(t, store, privateDerivativeStep(t, private.eventBase+19, private.issue, private.issue+"-early", "planner", "private-planner", "2026-12-20", "08:32", "08:40", true))
	store.Settle(t)
	if got := count(t, store, "SELECT count() FROM events.dispatch_records WHERE startsWith(subject, 'private.')"); got != 0 {
		t.Errorf("an upgrade stopped before its last migration stored %d private records, want none", got)
	}
	for _, c := range privateRecordDerivativeCases {
		assertPrivateDerivativeOutputs(t, store, c, "withheld")
	}
	last, err := telemetry.Statements(statementFile(t, privateRecordsAdmittedVersion))
	if err != nil {
		t.Fatal(err)
	}
	sendUnrecorded(t, store, last)
	for _, c := range privateRecordDerivativeCases {
		assertPrivateDerivativeOutputs(t, store, c, "withheld")
	}
	if applied := migrateThrough(t, store, privateRecordsAdmittedVersion); !slices.Equal(applied, []int{privateRecordsAdmittedVersion}) {
		t.Fatalf("an upgrade stopped before it recorded its last migration went on with %v, want %d again", applied, privateRecordsAdmittedVersion)
	}
	if applied := migrateThrough(t, store, privateRecordsAdmittedVersion); len(applied) != 0 {
		t.Fatalf("the repeated schema migration applied %v", applied)
	}
	if got := count(t, store, "SELECT count() FROM events.timeline_changes"); got != 0 {
		t.Errorf("the upgrade marked %d timelines changed, want none", got)
	}
	if got := store.Query(t, telemetrytest.Admin, through); got != throughBefore {
		t.Errorf("the upgrade moved the refresh's mark from %s to %s", throughBefore, got)
	}
	unmarked(4)

	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.issue_ci_rows (project, issue_key, computed_at) VALUES ('TL', '"+private.issue+"', now64(3, 'UTC'))"); err != nil {
		t.Fatal(err)
	}
	const cut = "SELECT max(stored_at) FROM events.visit_segment_rows WHERE project = 'TL' AND issue_key = "
	cutBefore := store.Query(t, telemetrytest.Admin, cut+"'"+private.issue+"'")
	refreshSegments(t, store)
	if got := store.Query(t, telemetrytest.Admin, cut+"'"+private.issue+"'"); got == cutBefore {
		t.Fatalf("a change in CI alone cut %s's segments again at %s, want later than %s", private.issue, got, cutBefore)
	}
	unmarked(4)
	for _, c := range privateRecordDerivativeCases {
		assertPrivateDerivativeOutputs(t, store, c, "withheld")
	}

	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "DROP VIEW events.private_record_issues_mv SYNC"); err != nil {
		t.Fatal(err)
	}
	publishPrivateDerivatives(t, store, private)
	assertPrivateDerivativeOutputs(t, store, private, "withheld")
	views, err := telemetry.Statements(statementFile(t, privateRecordDerivativesVersion))
	if err != nil {
		t.Fatal(err)
	}
	sendUnrecorded(t, store, []string{statementOf(t, views, "CREATE MATERIALIZED VIEW IF NOT EXISTS events.private_record_issues_mv")})
	publishPrivateDerivatives(t, store, private)
	assertPrivateDerivativeOutputs(t, store, private, "uncomputed")
	assertPrivateDerivativeOutputs(t, store, canonical, "withheld")
	refreshTimeline(t, store)
	if got := count(t, store, "SELECT count() FROM events.stage_visit_segments_public WHERE project = 'TL' AND issue_key = '"+private.issue+"'"); got != 0 {
		t.Errorf("%s's segments, cut before its private records, show %d public rows, want none", private.issue, got)
	}
	refreshSegments(t, store)
	unmarked(3)
	assertPrivateDerivativeAuthorized(t, store, private, "08:50", 40)
	assertPrivateDerivativeStored(t, store, private, "08:50")
	assertCanonicalDerivativeAuthorized(t, store, canonical)
	for _, state := range []string{"before a merge", "after a merge"} {
		t.Run(state, func(t *testing.T) {
			for _, c := range privateRecordDerivativeCases {
				assertPrivateDerivativeOutputs(t, store, c, "withheld")
			}
		})
		mergeStoredRows(t, store)
	}

	markAllTimelineIssues(t, store)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	unmarked(0)
	for _, c := range privateRecordDerivativeCases {
		assertPrivateDerivativeOutputs(t, store, c, "withheld")
	}
}

// TestAPublicReadOfOneIssueReadsNoOtherIssuesRecords: publicReadRows is the event store's own limit
// for one statement on 500,000 records of 15,000 issues, with no answer from a cache.
func TestAPublicReadOfOneIssueReadsNoOtherIssuesRecords(t *testing.T) {
	const publicReadRows = 16_384
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), privateRecordsVersion); err != nil {
		t.Fatalf("make the schema of the release before private records: %v", err)
	}
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), publicTimelineVisibility()); err != nil {
		t.Fatal(err)
	}
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`INSERT INTO events.dispatch_records (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT number + 1, 'step.recorded', 'TL', concat('TL-', toString(number % 15000 + 1)) AS issue, 'session', 'worker', toDateTime64('2026-12-20 08:00:00', 3, 'UTC'), '{}',
    concat('notifications.dispatch.record.TL.', issue, '.step.recorded'), 'TL', '', [], now64(3, 'UTC')
FROM numbers(500000)`)
	exec(`INSERT INTO events.issue_timeline_rows (project, issue_key, computed_at)
SELECT 'TL', concat('TL-', toString(number + 1)), toDateTime64('2026-12-20 09:00:00', 3, 'UTC') FROM numbers(15000)`)
	exec(`INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, computed_at)
SELECT project, issue_key, arrayResize(visits, 1), arrayResize(segments, 1), toDateTime64('2026-12-20 09:01:00', 3, 'UTC') FROM events.issue_timeline_rows WHERE project = 'TL'`)
	migrateThrough(t, store, privateRecordsAdmittedVersion)

	for _, stored := range []string{"without the mark", "with the mark"} {
		if stored == "with the mark" {
			exec(`INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, public_visits, public_segments, public_ready, computed_at)
SELECT project, issue_key, visits, segments, visits, segments, true, toDateTime64('2026-12-20 09:02:00', 3, 'UTC') FROM events.issue_timeline_rows FINAL WHERE project = 'TL'`)
		}
		for _, view := range []string{"stage_visits_public", "issue_timeline_public"} {
			t.Run(view+" "+stored, func(t *testing.T) {
				comment := "public-read-" + uuid.NewString()
				if got := store.Query(t, telemetrytest.Admin, "SELECT * FROM events."+view+" WHERE project = 'TL' AND issue_key = 'TL-7' SETTINGS log_comment = '"+comment+"', use_query_condition_cache = 0"); !strings.HasPrefix(got, "TL\tTL-7\t") || strings.Contains(got, "\n") {
					t.Fatalf("events.%s shows %q, want TL-7's one row", view, got)
				}
				read := testwait.Until(t, "the query log's row of "+comment, func() (int, bool) {
					exec("SYSTEM FLUSH LOGS")
					rows := count(t, store, "SELECT sum(read_rows) FROM system.query_log WHERE type = 'QueryFinish' AND log_comment = '"+comment+"'")
					return rows, rows > 0
				})
				if read > publicReadRows {
					t.Errorf("a read of one issue in events.%s read %d rows, want at most %d", view, read, publicReadRows)
				}
			})
		}
	}
}

func mergeStoredRows(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	for _, table := range []string{"issue_timeline_rows", "visit_segment_rows"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "OPTIMIZE TABLE events."+table+" FINAL SETTINGS alter_sync = 2"); err != nil {
			t.Fatalf("merge the parts of events.%s: %v", table, err)
		}
		if parts := count(t, store, "SELECT count() FROM system.parts WHERE active AND database = 'events' AND table = '"+table+"'"); parts != 1 {
			t.Fatalf("events.%s holds %d parts after its merge, want 1", table, parts)
		}
	}
}

func sendUnrecorded(t *testing.T, store *telemetrytest.Store, statements []string) {
	t.Helper()
	for _, statement := range statements {
		if err := store.Client(telemetrytest.Schema).Exec(t.Context(), statement); err != nil {
			t.Fatalf("send a statement of a migration that is not recorded: %s: %v", statement, err)
		}
	}
}

func TestAnUpgradeStoppedAtTheTimelineRefreshKeepsPublicVisitSegments(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), privateRecordDerivativesVersion); err != nil {
		t.Fatalf("make the schema before the derived views: %v", err)
	}
	store.GrantReaders(t)
	store.StartReader(t)
	changed := privateRecordDerivativeCases[0]
	seedPrivateRecordPublicDerivatives(t, store, []privateRecordDerivativeCase{changed})
	refreshTimeline(t, store)
	refreshSegments(t, store)

	statements, err := telemetry.Statements(statementFile(t, privateRecordDerivativesVersion))
	if err != nil {
		t.Fatal(err)
	}
	stop := slices.Index(statements, statementOf(t, statements, "ALTER TABLE events.issue_timeline_rows_refresh MODIFY QUERY"))
	sendUnrecorded(t, store, statements[:stop+1])
	refreshIssue(t, store, timelineProject, changed.issue)
	refreshSegments(t, store)
	if got := count(t, store, "SELECT count() FROM events.issue_timeline_rows FINAL WHERE project = 'TL' AND issue_key = '"+changed.issue+"' AND notEmpty(public_visits)"); got != 1 {
		t.Fatalf("the stopped upgrade stored %d rows of %s with public visits, want 1", got, changed.issue)
	}
	clearTimelineChanges(t, store)
	assertPrivateDerivativeOutputs(t, store, changed, "withheld")

	migrateThrough(t, store, privateRecordsAdmittedVersion)
	assertPrivateDerivativeOutputs(t, store, changed, "withheld")
}

func TestAStoredProofMarksItsTimelineAlsoWhenItsViewFails(t *testing.T) {
	store := migratedStore(t)
	admin := store.Client(telemetrytest.Admin)
	c := privateRecordDerivativeCases[0]
	seedPrivateRecordPublicDerivatives(t, store, []privateRecordDerivativeCase{c})
	publishPrivateDerivatives(t, store, c)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	clearTimelineChanges(t, store)

	if err := admin.Exec(t.Context(), "INSERT INTO events.dispatch_record_publications (project, project_key, issue_key, event_id, type, subject) "+
		"VALUES ('TL', 'TL', '"+c.other+"', 1, 'step.recorded', 'private.TL.notifications.dispatch.record.TL."+c.other+".step.recorded')"); err != nil {
		t.Fatal(err)
	}
	assertProofMarkedTimeline(t, store, c.other)
	clearTimelineChanges(t, store)

	if err := admin.Exec(t.Context(), "ALTER TABLE events.timeline_changes_record_publications_mv MODIFY QUERY "+
		"SELECT DISTINCT toLowCardinality(project) AS project, issue_key FROM events.dispatch_record_publications WHERE throwIf(project != '') = 0"); err != nil {
		t.Fatal(err)
	}
	current := publicTimelineVisibility()
	snapshot := telemetry.NewSnapshotForTest(store.Client(telemetrytest.Schema), current)
	store.AwaitLaterVisibilityWrite(t)
	if _, err := snapshot.Update(t.Context(), func(context.Context) ([]telemetry.Visibility, error) { return current, nil }); !telemetry.IsCode(err, throwIfValueIsNonZero) {
		t.Fatalf("a proof insert whose view fails reported %v, want ClickHouse's code %d", err, throwIfValueIsNonZero)
	}
	if got := count(t, store, "SELECT uniqExact(event_id) FROM events.dispatch_record_publications WHERE issue_key = '"+c.issue+"'"); got != 2 {
		t.Fatalf("the failed view left %d stored proofs of %s, want both", got, c.issue)
	}
	refreshDerivativeProofs(t, store, snapshot, current)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	assertPrivateDerivativeOutputs(t, store, c, "released")
}

func TestPrivateRecordPublicDerivatives(t *testing.T) {
	store := migratedStore(t)
	seedPrivateRecordPublicDerivatives(t, store, privateRecordDerivativeCases)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	clearTimelineChanges(t, store)
	checkPrivateRecordPublicDerivatives(t, store, privateRecordDerivativeCases)
}

func TestPrivateRecordPublicDerivativesSubsequentIngress(t *testing.T) {
	store := migratedStore(t)
	c := privateRecordDerivativeCases[0]
	seedPrivateRecordPublicDerivatives(t, store, []privateRecordDerivativeCase{c})
	publishPrivateDerivatives(t, store, c)
	current := publicTimelineVisibility()
	snapshot := telemetry.NewSnapshotForTest(store.Client(telemetrytest.Schema), current)
	refreshDerivativeProofs(t, store, snapshot, current)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	assertPrivateDerivativeStored(t, store, c, "08:50")
	assertPrivateDerivativeAuthorized(t, store, c, "08:50", 40)
	assertPrivateDerivativeOutputs(t, store, c, "released")

	publishDerivative(t, store, privateDerivativeStep(t, c.eventBase+22, c.issue, c.issue+"-main", "planner", "eligible-planner", "2026-12-20", "08:10", "08:54", true))
	store.Settle(t)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	assertPrivateDerivativeStored(t, store, c, "08:54")
	assertPrivateDerivativeAuthorized(t, store, c, "08:54", 44)
	assertPrivateDerivativeOutputs(t, store, c, "released")

	recordCount := count(t, store, "SELECT count() FROM events.dispatch_records FINAL")
	clearTimelineChanges(t, store)
	refreshDerivativeProofs(t, store, snapshot, current)
	assertProofMarkedTimeline(t, store, c.issue)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	assertPrivateDerivativeStored(t, store, c, "08:54")
	assertPrivateDerivativeAuthorized(t, store, c, "08:54", 44)
	assertPrivateDerivativeOutputs(t, store, c, "advanced")
	assertProofOnlyProgress(t, store, recordCount)
}

type privateRecordDerivativeCase struct {
	issue, other, launch string
	eventBase            int64
}

var privateRecordDerivativeCases = []privateRecordDerivativeCase{
	{issue: "TL-91", other: "TL-92", launch: "00000000-0000-4000-8000-000000000091", eventBase: 90000},
	{issue: "TL-93", other: "TL-94", launch: "00000000-0000-4000-8000-000000000093", eventBase: 90100},
}

func publicTimelineVisibility() []telemetry.Visibility {
	return []telemetry.Visibility{{Project: timelineProject, Visibility: model.ProjectPublic, EventID: 77}}
}

func seedPrivateRecordPublicDerivatives(t *testing.T, store *telemetrytest.Store, cases []privateRecordDerivativeCase) {
	t.Helper()
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), publicTimelineVisibility()); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		f := newTimelineFixture(t)
		f.event = c.eventBase
		for _, issue := range []string{c.issue, c.other} {
			f.issue(issue, "issue.created", "2026-12-20T08:00:00Z", "2026-12-20T08:00:00Z", "todo", []string{"type:proof"}, []string{}, "")
			f.issue(issue, "issue.closed", "2026-12-20T10:00:00Z", "2026-12-20T08:00:00Z", "done", []string{"type:proof"}, []string{}, "")
		}
		f.dispatch(c.issue, "comment.created", "2026-12-20T09:00:00Z", farm, map[string]any{
			"id": c.launch, "body": "Stage started: tester " + c.issue + "-tester\nSession: eligible-tester\nModel: launch-model\nRole files: roles-v1\nBase: base-v1",
		})
		f.dispatch(c.issue, "comment.created", "2026-12-20T09:20:00Z", farm, map[string]any{
			"id": c.launch + "-end", "body": "Stage ended: " + c.issue + "-tester, exit 0",
		})
		f.send(store)
		for _, message := range []telemetrytest.Message{
			privateDerivativeStep(t, c.eventBase+10, c.issue, c.issue+"-main", "planner", "eligible-planner", "2026-12-20", "08:10", "08:30", false),
			privateDerivativeStep(t, c.eventBase+11, c.other, c.other+"-other", "reviewer", "eligible-other", "2026-12-20", "08:15", "08:25", false),
		} {
			publishDerivative(t, store, message)
		}
	}
	store.Settle(t)
}

func clearTimelineChanges(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "TRUNCATE TABLE events.timeline_changes SYNC"); err != nil {
		t.Fatal(err)
	}
	if got := count(t, store, "SELECT count() FROM events.timeline_changes"); got != 0 {
		t.Fatalf("events.timeline_changes retains %d earlier change marks", got)
	}
}

func readPrivateRecords(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	const records = contracts.PrivatePrefix + "*." + contracts.DispatchRecordTopicPrefix + ">"
	info, err := store.JS.ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
	if err != nil {
		t.Fatalf("read the durable before it takes private records: %v", err)
	}
	if slices.ContainsFunc(info.Config.FilterSubjects, func(filter string) bool { return bus.SubjectContains(filter, records) }) {
		return
	}
	info.Config.FilterSubjects = append(info.Config.FilterSubjects, records)
	if _, err := store.JS.UpdateConsumer(bus.Stream, &info.Config); err != nil {
		t.Fatalf("add private records to the durable: %v", err)
	}
}

func publishDerivative(t *testing.T, store *telemetrytest.Store, message telemetrytest.Message) {
	t.Helper()
	if strings.HasPrefix(message.Subject, contracts.PrivatePrefix) {
		bustest.CarryPrivateRecords(t, store.JS)
		readPrivateRecords(t, store)
	}
	telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "stored", Subject: message.Subject, Body: message.Data})
}

func publishPrivateDerivatives(t *testing.T, store *telemetrytest.Store, c privateRecordDerivativeCase) {
	t.Helper()
	for _, message := range []telemetrytest.Message{
		privateDerivativeStep(t, c.eventBase+20, c.issue, c.issue+"-main", "planner", "eligible-planner", "2026-12-20", "08:10", "08:50", true),
		privateDerivativeStep(t, c.eventBase+21, c.issue, c.issue+"-absorber", "tester", "eligible-tester", "2026-12-20", "08:55", "09:25", true),
	} {
		publishDerivative(t, store, message)
		publishDerivative(t, store, message)
	}
	store.Settle(t)
	query := "SELECT arraySort(groupUniqArray(event_id)), uniqExactIf(event_id, startsWith(subject, 'private.TL.')) " +
		"FROM events.dispatch_records FINAL WHERE project = 'TL' AND issue_key = '" + c.issue + "'"
	want := fmt.Sprintf("[%d,%d,%d]\t2", c.eventBase+10, c.eventBase+20, c.eventBase+21)
	if got := store.Query(t, telemetrytest.DispatchReader, query); got != want {
		t.Errorf("authorized typed records lost a private physical input: got %s, want %s", got, want)
	}
}

func refreshDerivativeProofs(t *testing.T, store *telemetrytest.Store, snapshot *telemetry.Snapshot, current []telemetry.Visibility) {
	t.Helper()
	store.AwaitLaterVisibilityWrite(t)
	if _, err := snapshot.Update(t.Context(), func(context.Context) ([]telemetry.Visibility, error) { return current, nil }); err != nil {
		t.Fatalf("refresh derived record proofs: %v", err)
	}
}

func assertProofMarkedTimeline(t *testing.T, store *telemetrytest.Store, issue string) {
	t.Helper()
	if got := count(t, store, "SELECT count() FROM events.timeline_changes WHERE project = 'TL' AND issue_key = '"+issue+"'"); got == 0 {
		t.Errorf("exact proofs of %s were stored, but its derived timeline was not marked changed", issue)
	}
}

func assertProofOnlyProgress(t *testing.T, store *telemetrytest.Store, recordCount int) {
	t.Helper()
	if got := count(t, store, "SELECT count() FROM events.dispatch_records FINAL"); got != recordCount {
		t.Errorf("proof-only projection progress required a later record: before %d, after %d", recordCount, got)
	}
	if got := store.Query(t, telemetrytest.Schema, "SELECT groupUniqArray(event_id) FROM events.project_visibility WHERE project_key = 'TL'"); got != "[77]" {
		t.Errorf("SQL-only derived reopening changed Hp: got %s, want [77]", got)
	}
}

func privateDerivativeStep(t *testing.T, id int64, issue, run, role, worker, day, start, end string, private bool) telemetrytest.Message {
	t.Helper()
	payload := map[string]any{
		"id": run, "issue": issue, "kind": "step", "role": role, "session": worker, "attempt": 1, "started_at": day + "T" + start + ":00Z",
	}
	recorded := start
	if end != "" {
		recorded, payload["ended_at"], payload["result"] = end, day+"T"+end+":00Z", "passed"
	}
	at, err := time.Parse(time.RFC3339, day+"T"+recorded+":00Z")
	if err != nil {
		t.Fatal(err)
	}
	modelName := "eligible-model"
	if private {
		modelName = "private-model"
	}
	payload["model"] = modelName
	item, subjects, err := outbox.Envelope(model.Event{
		ID: id, Project: timelineProject, IssueKey: &issue, Type: "step.recorded", Actor: daemon, CreatedAt: at,
		Payload: payload,
	}, "")
	if err != nil || len(subjects) != 1 {
		t.Fatalf("encode derivative step %d: %v, subjects %v", id, err, subjects)
	}
	if private {
		item.Topic = contracts.PrivateSubject(timelineProject, item.Topic)
	}
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Message{Subject: item.Topic, Data: body}
}

func checkPrivateRecordPublicDerivatives(t *testing.T, store *telemetrytest.Store, cases []privateRecordDerivativeCase) {
	t.Helper()
	current := publicTimelineVisibility()
	snapshot := telemetry.NewSnapshotForTest(store.Client(telemetrytest.Schema), current)
	for _, c := range cases {
		assertPrivateDerivativeOutputs(t, store, c, "withheld")
	}
	store.AwaitLaterVisibilityWrite(t)
	if _, err := snapshot.Update(t.Context(), func(context.Context) ([]telemetry.Visibility, error) {
		stale := slices.Clone(current)
		publishPrivateDerivatives(t, store, cases[0])
		stale[0].Repositories = []string{"example/stale"}
		return stale, nil
	}); err != nil {
		t.Fatalf("store a stale-public observation delayed by private derivative ingress: %v", err)
	}
	refreshTimeline(t, store)
	refreshSegments(t, store)
	assertPrivateDerivativeAuthorized(t, store, cases[0], "08:50", 40)
	assertPrivateDerivativeStored(t, store, cases[0], "08:50")
	assertPrivateDerivativeOutputs(t, store, cases[0], "withheld")
	publishPrivateDerivatives(t, store, cases[1])
	assertPrivateDerivativeAuthorized(t, store, cases[1], "08:50", 40)
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT project_key FROM events.public_projects WHERE project_key = 'TL'"); got != "TL" {
		t.Fatalf("the contradictory public-project control is %q, want TL", got)
	}
	assertPrivateDerivativeOutputs(t, store, cases[1], "withheld")
	recordCount := count(t, store, "SELECT count() FROM events.dispatch_records FINAL")
	current[0].Visibility = model.ProjectPrivate
	refreshDerivativeProofs(t, store, snapshot, current)
	assertPrivateDerivativeOutputs(t, store, cases[0], "hidden")
	clearTimelineChanges(t, store)
	current[0].Visibility = model.ProjectPublic
	refreshDerivativeProofs(t, store, snapshot, current)
	for _, c := range cases {
		assertPrivateDerivativeOutputs(t, store, c, "withheld")
	}
	refreshDerivativeProofs(t, store, snapshot, current)
	for _, c := range cases {
		assertProofMarkedTimeline(t, store, c.issue)
	}
	refreshTimeline(t, store)
	refreshSegments(t, store)
	for i, c := range cases {
		order := "refresh-before-proof"
		if i == 1 {
			order = "proof-before-refresh"
		}
		t.Run(order, func(t *testing.T) {
			assertPrivateDerivativeOutputs(t, store, c, "released")
		})
	}
	assertProofOnlyProgress(t, store, recordCount)
}

func assertCanonicalDerivativeAuthorized(t *testing.T, store *telemetrytest.Store, c privateRecordDerivativeCase) {
	t.Helper()
	const live = "SELECT stage, vid, formatDateTime(started_at, '%H:%i'), formatDateTime(ended_at, '%H:%i'), minutes, model FROM events.stage_visits"
	const stored = "SELECT v.stage, v.vid, formatDateTime(v.started_at, '%H:%i'), formatDateTime(v.ended_at, '%H:%i'), v.minutes, v.model " +
		"FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v"
	for issue, want := range map[string]string{
		c.issue: fmt.Sprintf("planner\tstep/%s-main\t08:10\t08:30\t20\teligible-model\ntester\tcomment/%s\t09:00\t09:20\t20\tlaunch-model", c.issue, c.launch),
		c.other: fmt.Sprintf("reviewer\tstep/%s-other\t08:15\t08:25\t10\teligible-model", c.other),
	} {
		where := " WHERE project = 'TL' AND issue_key = '" + issue + "' ORDER BY 3"
		if got := store.Query(t, telemetrytest.DispatchReader, live+where); got != want {
			t.Errorf("authorized stage inputs changed %s's canonical visits:\n got %s\nwant %s", issue, got, want)
		}
		if got := store.Query(t, telemetrytest.DispatchReader, stored+where); got != want {
			t.Errorf("authorized stored visits changed %s's canonical visits:\n got %s\nwant %s", issue, got, want)
		}
	}
}

func assertPrivateDerivativeStored(t *testing.T, store *telemetrytest.Store, c privateRecordDerivativeCase, plannerEnd string) {
	t.Helper()
	query := "SELECT v.stage, v.vid, formatDateTime(v.ended_at, '%H:%i') FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v " +
		"WHERE project = 'TL' AND issue_key = '" + c.issue + "' ORDER BY v.started_at, v.vid"
	want := "planner\tstep/" + c.issue + "-main\t" + plannerEnd + "\ntester\tstep/" + c.issue + "-absorber\t09:25"
	if got := store.Query(t, telemetrytest.DispatchReader, query); got != want {
		t.Errorf("authorized stored visits lost the private record's effects:\n got %s\nwant %s", got, want)
	}
	plannerMinutes, handoverMinutes := 40, 5
	if plannerEnd == "08:54" {
		plannerMinutes, handoverMinutes = 44, 1
	}
	for _, figures := range []struct{ view, columns, order, want string }{
		{"issue_stage_figures", "stage, visits, open_visits, minutes, repeat_visits, repeat_minutes", "stage",
			fmt.Sprintf("planner\t1\t0\t%d\t0\t0\ntester\t1\t0\t30\t0\t0", plannerMinutes)},
		{"issue_segment_figures", "kind, segment, segments, minutes, open", "kind, segment",
			fmt.Sprintf("stage\tplanner\t1\t%d\t0\nstage\ttester\t1\t30\t0\nwait\tbefore first stage\t1\t10\t0\nwait\thandover\t1\t%d\t0\nwait\tto done\t1\t35\t0", plannerMinutes, handoverMinutes)},
	} {
		query := "SELECT " + figures.columns + " FROM events." + figures.view + " WHERE project = 'TL' AND issue_key = '" + c.issue + "' ORDER BY " + figures.order
		if got := store.Query(t, telemetrytest.DispatchReader, query); got != figures.want {
			t.Errorf("%s must count the issue's public and private records together:\n got %s\nwant %s", figures.view, got, figures.want)
		}
	}
}

func assertPrivateDerivativeAuthorized(t *testing.T, store *telemetrytest.Store, c privateRecordDerivativeCase, plannerEnd string, plannerMinutes int) {
	t.Helper()
	query := "SELECT stage, vid, formatDateTime(started_at, '%H:%i'), formatDateTime(ended_at, '%H:%i'), minutes, model " +
		"FROM events.stage_visits WHERE project = 'TL' AND issue_key = '" + c.issue + "' ORDER BY started_at, vid"
	want := fmt.Sprintf("planner\tstep/%s-main\t08:10\t%s\t%d\tprivate-model\ntester\tstep/%s-absorber\t08:55\t09:25\t30\tlaunch-model",
		c.issue, plannerEnd, plannerMinutes, c.issue)
	if got := store.Query(t, telemetrytest.DispatchReader, query); got != want {
		t.Errorf("authorized stage inputs lost the private same-run update or launch absorption:\n got %s\nwant %s", got, want)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT arraySort(groupUniqArray(ref)) FROM events.issue_events WHERE project = 'TL' AND issue_key = '"+c.issue+"' AND source = 'record'"); !strings.Contains(got, fmt.Sprint(c.eventBase+20)) || !strings.Contains(got, fmt.Sprint(c.eventBase+21)) {
		t.Errorf("authorized issue events lost private record identities: %s", got)
	}
}

func assertPrivateDerivativeOutputs(t *testing.T, store *telemetrytest.Store, c privateRecordDerivativeCase, state string) {
	t.Helper()
	where := " WHERE project = 'TL' AND issue_key = '" + c.issue + "'"
	window := "(issues = '" + c.issue + "', since = '2026-12-20 00:00:00', until = '2026-12-21 00:00:00')"
	withheldVisits := fmt.Sprintf("planner\t1\tstep/%s-main\t08:10\t08:30\tstep\tstep\t20\teligible-model\ntester\t1\tcomment/%s\t09:00\t09:20\tstage_started\tstage_ended\t20\tlaunch-model", c.issue, c.launch)
	plannerEnd, plannerMinutes, handoverMinutes, plannerShare := "08:50", 40, 5, "0.333333"
	releasedRecords := fmt.Sprintf("['%d','%d','%d']", c.eventBase+10, c.eventBase+20, c.eventBase+21)
	if state == "advanced" {
		plannerEnd, plannerMinutes, handoverMinutes, plannerShare = "08:54", 44, 1, "0.366667"
		releasedRecords = fmt.Sprintf("['%d','%d','%d','%d']", c.eventBase+10, c.eventBase+20, c.eventBase+21, c.eventBase+22)
	}
	releasedVisits := fmt.Sprintf("planner\t1\tstep/%s-main\t08:10\t%s\tstep\tstep\t%d\tprivate-model\ntester\t1\tstep/%s-absorber\t08:55\t09:25\tstep\tstep\t30\tlaunch-model", c.issue, plannerEnd, plannerMinutes, c.issue)
	withheldIntervals := fmt.Sprintf("1\t08:00\t08:10\t10\twait\tbefore first stage\t\t\n2\t08:10\t08:30\t20\tstage\tplanner\tstep/%s-main\t1\n3\t08:30\t09:00\t30\twait\thandover\t\t\n4\t09:00\t09:20\t20\tstage\ttester\tcomment/%s\t1\n5\t09:20\t10:00\t40\twait\tto done\t\t", c.issue, c.launch)
	releasedIntervals := fmt.Sprintf("1\t08:00\t08:10\t10\twait\tbefore first stage\t\t\n2\t08:10\t%[2]s\t%[3]d\tstage\tplanner\tstep/%[1]s-main\t1\n3\t%[2]s\t08:55\t%[4]d\twait\thandover\t\t\n4\t08:55\t09:25\t30\tstage\ttester\tstep/%[1]s-absorber\t1\n5\t09:25\t10:00\t35\twait\tto done\t\t", c.issue, plannerEnd, plannerMinutes, handoverMinutes)
	withheldSegments := fmt.Sprintf("planner\tstep/%s-main\tci\t0\t1200\nplanner\tstep/%s-main\tmerge_queue\t0\t1200\nplanner\tstep/%s-main\tother\t1200\t1200\nplanner\tstep/%s-main\tspec_lock\t0\t1200\ntester\tcomment/%s\tci\t0\t1200\ntester\tcomment/%s\tmerge_queue\t0\t1200\ntester\tcomment/%s\tother\t1200\t1200\ntester\tcomment/%s\tspec_lock\t0\t1200", c.issue, c.issue, c.issue, c.issue, c.launch, c.launch, c.launch, c.launch)
	releasedSegments := fmt.Sprintf("planner\tstep/%[1]s-main\tci\t0\t%[2]d\nplanner\tstep/%[1]s-main\tmerge_queue\t0\t%[2]d\nplanner\tstep/%[1]s-main\tother\t%[2]d\t%[2]d\nplanner\tstep/%[1]s-main\tspec_lock\t0\t%[2]d\ntester\tstep/%[1]s-absorber\tci\t0\t1800\ntester\tstep/%[1]s-absorber\tmerge_queue\t0\t1800\ntester\tstep/%[1]s-absorber\tother\t1800\t1800\ntester\tstep/%[1]s-absorber\tspec_lock\t0\t1800", c.issue, plannerMinutes*60)
	intervalColumns := "position, formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), minutes, kind, segment, ref, detail"
	checks := []struct {
		path, columns, suffix, order, withheld, released string
	}{
		{"issue_events_public", "arraySort(groupUniqArray(ref))", where + " AND source = 'record'", "",
			fmt.Sprintf("['%d']", c.eventBase+10), releasedRecords},
		{"stage_visits_public", "stage, visit, vid, formatDateTime(started_at, '%H:%i'), formatDateTime(ended_at, '%H:%i'), start_record, end_record, minutes, model", where, " ORDER BY started_at, vid", withheldVisits, releasedVisits},
		{"stage_visit_versions_public", "stage, visit, vid, start_record, workflow_version, base, version_source", where, " ORDER BY started_at, vid",
			fmt.Sprintf("planner\t1\tstep/%s-main\tstep\t\t\tmissing\ntester\t1\tcomment/%s\tstage_started\troles-v1\tbase-v1\trole_files", c.issue, c.launch),
			fmt.Sprintf("planner\t1\tstep/%s-main\tstep\t\t\tmissing\ntester\t1\tstep/%s-absorber\tstep\t\t\tmissing", c.issue, c.issue)},
		{"issue_stage_figures_public", "stage, visits, open_visits, minutes, repeat_visits, repeat_minutes", where, " ORDER BY stage",
			"planner\t1\t0\t20\t0\t0\ntester\t1\t0\t20\t0\t0", fmt.Sprintf("planner\t1\t0\t%d\t0\t0\ntester\t1\t0\t30\t0\t0", plannerMinutes)},
		{"issue_timeline_public", intervalColumns, where, " ORDER BY position", withheldIntervals, releasedIntervals},
		{"issue_intervals_public", intervalColumns, where, " ORDER BY position", withheldIntervals, releasedIntervals},
		{"issue_segment_figures_public", "kind, segment, segments, minutes, open", where, " ORDER BY kind, segment",
			"stage\tplanner\t1\t20\t0\nstage\ttester\t1\t20\t0\nwait\tbefore first stage\t1\t10\t0\nwait\thandover\t1\t30\t0\nwait\tto done\t1\t40\t0",
			fmt.Sprintf("stage\tplanner\t1\t%d\t0\nstage\ttester\t1\t30\t0\nwait\tbefore first stage\t1\t10\t0\nwait\thandover\t1\t%d\t0\nwait\tto done\t1\t35\t0", plannerMinutes, handoverMinutes)},
		{"stage_visit_segments_public", "stage, vid, segment, seconds, visit_seconds", where, " ORDER BY stage, vid, segment", withheldSegments, releasedSegments},
		{"stage_stats_public", "kind, segment, ended, p50_minutes, round(hours * 60)", window, " ORDER BY kind, segment",
			"stage\tplanner\t1\t20\t20\nstage\ttester\t1\t20\t20\nwait\tbefore first stage\t1\t10\t10\nwait\thandover\t1\t30\t30\nwait\tto done\t1\t40\t40",
			fmt.Sprintf("stage\tplanner\t1\t%[1]d\t%[1]d\nstage\ttester\t1\t30\t30\nwait\tbefore first stage\t1\t10\t10\nwait\thandover\t1\t%[2]d\t%[2]d\nwait\tto done\t1\t35\t35", plannerMinutes, handoverMinutes)},
		{"issue_type_summaries_public", "finished, finished_last_7_days, p50_hours_to_finish, p90_hours_to_finish, open_visits, waiting_visits, largest_segment, round(largest_share, 6)", window, "",
			"1\t1\t2\t2\t0\t0\twait to done\t0.333333", "1\t1\t2\t2\t0\t0\tstage planner\t" + plannerShare},
		{"dispatch_records_public", "arraySort(groupUniqArray(toString(event_id)))", where, "",
			fmt.Sprintf("['%d']", c.eventBase+10), releasedRecords},
	}
	for _, check := range checks {
		want := check.withheld
		if state == "released" || state == "advanced" {
			want = check.released
		}
		query := "SELECT " + check.columns + " FROM events." + check.path + check.suffix + check.order
		if state == "uncomputed" {
			want = map[string]string{"issue_events_public": check.withheld, "dispatch_records_public": check.withheld,
				"issue_type_summaries_public": "1\t1\t2\t2\t0\t0\t\\N\t\\N"}[check.path]
		}
		if state == "hidden" {
			query, want = "SELECT count() FROM events."+check.path+check.suffix, "0"
		}
		if got := store.Query(t, telemetrytest.Reader, query); got != want {
			t.Errorf("%s %s must equal eligible-only rows and preserve the public neighbour:\n got %s\nwant %s\nstill withheld: %t", check.path, state, got, want, got == check.withheld)
		}
	}
	if state != "hidden" {
		if got := store.Query(t, telemetrytest.Reader, "SELECT stage, vid, minutes FROM events.stage_visits_public WHERE project = 'TL' AND issue_key = '"+c.other+"'"); got != "reviewer\tstep/"+c.other+"-other\t10" {
			t.Errorf("private input removed or changed another issue's canonical public visit: %q", got)
		}
	}
}

// TestAStoreWithoutThePrivateRecordsUpgradesToAFreshOne: a store can have applied later migrations
// before those of the private records, so its upgrade takes them out of order.
func TestAStoreWithoutThePrivateRecordsUpgradesToAFreshOne(t *testing.T) {
	requireUpgradeToAFreshStore(t, privateRecordsVersion, privateRecordDerivativesVersion, privateRecordsAdmittedVersion)
}

// TestAStoreWithoutTheStageVisitRepairsUpgradesToAFreshOne: such a store can lack
// stageVisitRepairsVersion too. It is a test of its own because each store after a target's first
// applies every migration, and two such upgrades outlast the time of one test.
func TestAStoreWithoutTheStageVisitRepairsUpgradesToAFreshOne(t *testing.T) {
	requireUpgradeToAFreshStore(t, stageVisitRepairsVersion, privateRecordsVersion, privateRecordDerivativesVersion, privateRecordsAdmittedVersion)
}

// requireUpgradeToAFreshStore fails unless a store that applies the migrations late after all others
// holds the definitions of a fresh one, shows the public the same before it computes an issue again,
// and computes the same visits for the same records once it does.
func requireUpgradeToAFreshStore(t *testing.T, late ...int) {
	t.Helper()
	type outcome struct {
		definitions map[string]string
		visits      string
	}
	fill := func(t *testing.T, store *telemetrytest.Store) {
		t.Helper()
		store.GrantReaders(t)
		store.StartReader(t)
		seedPrivateRecordPublicDerivatives(t, store, privateRecordDerivativeCases)
		refreshTimeline(t, store)
		refreshSegments(t, store)
	}
	read := func(t *testing.T, store *telemetrytest.Store) outcome {
		t.Helper()
		for _, c := range privateRecordDerivativeCases {
			assertPrivateDerivativeOutputs(t, store, c, "withheld")
		}
		for _, table := range []string{"issue_timeline_rows", "visit_segment_rows"} {
			if got := store.Query(t, telemetrytest.Admin, "SELECT count() > 0, countIf(NOT public_ready) FROM events."+table+" FINAL"); got != "1\t0" {
				t.Errorf("events.%s holds (any row, rows without the mark) %s after a refresh of the newest schema, want 1, 0", table, got)
			}
		}
		return outcome{definitions: storeDefinitions(t, store), visits: store.Query(t, telemetrytest.Admin, "SELECT project, issue_key, "+
			"arrayMap(v -> (v.stage, v.visit, v.vid, v.started_at, v.ended_at, v.session, v.attempt, v.result), visits), "+
			"arrayMap(v -> (v.stage, v.visit, v.vid, v.started_at, v.ended_at, v.session, v.attempt, v.result), public_visits) "+
			"FROM events.issue_timeline_rows FINAL ORDER BY project, issue_key")}
	}
	var fresh outcome
	t.Run("fresh", func(t *testing.T) {
		store := sharedStore.Start(t, telemetrytest.EnvOptions())
		store.MigrateSchema(t)
		fill(t, store)
		fresh = read(t, store)
	})
	if len(fresh.definitions) == 0 || strings.Count(fresh.visits, "\n") < len(privateRecordDerivativeCases) {
		t.Fatalf("the fresh store holds %d definitions and these visits, so there is nothing to compare:\n%s", len(fresh.definitions), fresh.visits)
	}
	t.Run("upgraded", func(t *testing.T) {
		store := sharedStore.Start(t, telemetrytest.EnvOptions())
		held, err := telemetry.MigrateWithout(t.Context(), store.Client(telemetrytest.Schema), late...)
		if err != nil {
			t.Fatalf("apply the migrations other than %v: %v", late, err)
		}
		if newest := held[len(held)-1]; newest < privateRecordsAdmittedVersion {
			t.Fatalf("the store's newest migration is %d, want one after %d", newest, privateRecordsAdmittedVersion)
		}
		fill(t, store)
		if applied := store.MigrateSchema(t); !slices.Equal(applied, late) {
			t.Fatalf("the upgrade applied %v, want %v", applied, late)
		}
		for _, c := range privateRecordDerivativeCases {
			assertPrivateDerivativeOutputs(t, store, c, "withheld")
		}
		markAllTimelineIssues(t, store)
		refreshTimeline(t, store)
		refreshSegments(t, store)

		upgraded := read(t, store)
		for _, name := range slices.Sorted(maps.Keys(fresh.definitions)) {
			if upgraded.definitions[name] != fresh.definitions[name] {
				t.Errorf("events.%s after the upgrade:\n%s\nin a fresh store:\n%s", name, upgraded.definitions[name], fresh.definitions[name])
			}
		}
		for _, name := range slices.Sorted(maps.Keys(upgraded.definitions)) {
			if _, ok := fresh.definitions[name]; !ok {
				t.Errorf("the upgraded store holds events.%s, and a fresh one does not", name)
			}
		}
		if upgraded.visits != fresh.visits {
			t.Errorf("the stored visits after the upgrade:\n%s\nin a fresh store:\n%s", upgraded.visits, fresh.visits)
		}
	})
}

func storeDefinitions(t *testing.T, store *telemetrytest.Store) map[string]string {
	t.Helper()
	const query = "SELECT name, replaceRegexpAll(create_table_query, '(, )?(fsync_after_insert|fsync_part_directory) = [01]', '') FROM system.tables WHERE database = 'events'"
	definitions := map[string]string{}
	for line := range strings.Lines(store.Query(t, telemetrytest.Admin, query)) {
		name, definition, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		definitions[name] = definition
	}
	return definitions
}
