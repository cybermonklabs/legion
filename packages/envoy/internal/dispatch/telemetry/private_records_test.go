package telemetry_test

import (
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const privateRecordsVersion = 20261226033946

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
		{Project: "BB", Visibility: model.ProjectPrivate, EventID: 2},
	}); err != nil {
		t.Fatal(err)
	}
	tableShape := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, "SELECT name, type FROM system.columns WHERE database = 'events' AND table = 'dispatch_records' ORDER BY position") + "\n" +
			store.Query(t, telemetrytest.Admin, "SELECT sorting_key FROM system.tables WHERE database = 'events' AND name = 'dispatch_records'")
	}
	shapeBefore := tableShape()
	publicBefore := store.Query(t, telemetrytest.Admin, "SHOW CREATE TABLE events.dispatch_records_public")
	securityBefore := store.Query(t, telemetrytest.Admin, "SELECT extract(create_table_query, 'DEFINER = [^ ]+ SQL SECURITY [A-Z]+') FROM system.tables WHERE database = 'events' AND name = 'dispatch_records_mv'")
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
	store.Settle(t)
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'AA'", "[1001]")

	publish(privateRecordMessage(t, "plan-recorded.json", "BB", 1101, true))
	publish(privateRecordMessage(t, "step-recorded.json", "AA", 1002, false))
	store.Settle(t)
	assertIDs(telemetrytest.Admin, "dispatch_records", "project = 'BB'", "[]")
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
	assertIDs(telemetrytest.Admin, "dispatch_records", "project = 'BB'", "[]")
	store.StopReader(t)

	if applied := store.MigrateSchema(t); !slices.Equal(applied, []int{privateRecordsVersion}) {
		t.Fatalf("the upgrade applied %v, want just %d", applied, privateRecordsVersion)
	}
	if applied := store.MigrateSchema(t); len(applied) != 0 {
		t.Fatalf("the repeated schema migration applied %v", applied)
	}
	if got := tableShape(); got != shapeBefore {
		t.Fatalf("migration changed the typed columns or key: before %s, after %s", shapeBefore, got)
	}
	if got := store.Query(t, telemetrytest.Admin, "SHOW CREATE TABLE events.dispatch_records_public"); got != publicBefore {
		t.Fatal("migration changed the public view")
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT extract(create_table_query, 'DEFINER = [^ ]+ SQL SECURITY [A-Z]+') FROM system.tables WHERE database = 'events' AND name = 'dispatch_records_mv'"); got != securityBefore {
		t.Fatalf("migration changed SQL security: before %s, after %s", securityBefore, got)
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
	assertIDs(telemetrytest.Admin, "dispatch_records", "project = 'BB'", "[3001,3002]")
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project = 'AA'", "[1001,1002,1003,2001,2002]")
	assertIDs(telemetrytest.Reader, "dispatch_records_public", "project IN ('BB', 'CC')", "[]")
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
	visibility := model.ProjectPublic
	if private {
		visibility = model.ProjectPrivate
	}
	item, subjects, err := outbox.Envelope(event, "", visibility)
	if err != nil || len(subjects) != 1 {
		t.Fatalf("encode producer record %d: %v, subjects %v", id, err, subjects)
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
