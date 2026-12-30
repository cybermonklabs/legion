package telemetry_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

func TestPrivateIssueMigrationKeepsPublicRowsAndStoresOnlyMatchingPrivateFrames(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), 20261229090635); err != nil {
		t.Fatal(err)
	}
	holdTimelineRefreshes(t, store)
	insertPrivateIssueRows(t, store, privateIssueRow(t, 99101, "AA", "notifications.dispatch.issue.AA.AA-1.issue.updated", "issue.updated", 99101))
	store.MigrateSchema(t)
	store.GrantReaders(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "AA", Visibility: model.ProjectPublic, EventID: 99101},
		{Project: "BB", Visibility: model.ProjectPrivate, EventID: 99101},
	}); err != nil {
		t.Fatal(err)
	}
	insertPrivateIssueRows(t, store,
		privateIssueRow(t, 99102, "BB", "private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated", "issue.updated", 99102),
		privateIssueRow(t, 99103, "BB", "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", "workflow.task.dependency_changed", 99103),
		privateIssueRow(t, 99104, "BB", "private.AA.notifications.dispatch.issue.BB.BB-1.issue.updated", "issue.updated", 99104),
		privateIssueRow(t, 99105, "BB", "private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated", "issue.updated", 99106),
		privateIssueRow(t, 99106, "BB", "private.BB.notifications.dispatch.issue.BB.BB-2.issue.updated", "issue.updated", 99106),
		privateIssueRow(t, 99107, "BB", "private.BB.notifications.dispatch.issue.BB-1.workflow.task.dependency_changed", "workflow.task.dependency_changed", 99107),
		privateIssueRow(t, 99108, "BB", "private.BB.notifications.dispatch.issue.BB-1.issue.updated", "issue.updated", 99108),
	)
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT event_id FROM events.dispatch_events FINAL WHERE event_id BETWEEN 99101 AND 99108 ORDER BY event_id"); got != "99101\n99102\n99103" {
		t.Fatalf("stored event identities = %q, want old public, matching private issue and target reconciliation only", got)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT sent_visibility, sent_revision FROM events.dispatch_events FINAL WHERE event_id = 99101"); got != "\t\\N" {
		t.Fatalf("the event stored before its row had a sent state reads %q, want no state and no revision", got)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT event_id FROM events.dispatch_events_public WHERE event_id BETWEEN 99101 AND 99108 ORDER BY event_id"); got != "99101" {
		t.Fatalf("public reader received private event identity: %q", got)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT toUnixTimestamp64Milli(issued_at), actor_kind, actor_id FROM events.dispatch_events FINAL WHERE event_id = 99103"); got != "1700000000000\t\t" {
		t.Fatalf("target reconciliation changed its time or gained source actor metadata: %q", got)
	}
}

func privateIssueRow(t *testing.T, id int64, project, subject, kind string, payloadID int64) map[string]string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"id": payloadID, "issue_key": project + "-1", "project": project, "type": kind})
	if err != nil {
		t.Fatal(err)
	}
	item := contracts.Envelope{
		EventID: fmt.Sprintf("dispatch-%d", id), Source: "dispatch", SourceEventID: fmt.Sprint(id),
		Topic: subject, DedupeKey: fmt.Sprintf("dispatch-%d", id), IssuedAt: 1700000000000, Payload: string(payload),
	}
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"stream": "ENVOY_NOTIFICATIONS", "subject": subject, "body": string(body)}
}

func insertPrivateIssueRows(t *testing.T, store *telemetrytest.Store, rows ...map[string]string) {
	t.Helper()
	var text strings.Builder
	for _, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		text.Write(encoded)
		text.WriteByte('\n')
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+text.String()); err != nil {
		t.Fatal(err)
	}
}
