//go:build testhooks

package documents_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	goalCheckFirst  = "# Goal check\n\nThe goal holds.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nWatch the queue.\n:::\n"
	goalCheckSecond = "# Goal check\n\nThe goal holds on the first day.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nWatch the queue.\n:::\n"
	goalCheckFourth = "# Goal check\n\nThe goal holds on the first and second day.\n\n:::callout{#c1 kind=\"warning\" title=\"\"}\nWatch the queue.\n:::\n"
)

func dispatchLog(t *testing.T, handler http.Handler) []model.Event {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log?after=0&limit=1000", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the event log: status=%d body=%.300s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[[]model.Event](t, response)
}

func publishDispatchEvent(t *testing.T, eventStore *telemetrytest.Store, event model.Event, standIn bool) uint64 {
	t.Helper()
	item, subjects, err := outbox.Envelope(event, "")
	if err != nil {
		t.Fatalf("envelope event %d (%s): %v", event.ID, event.Type, err)
	}
	if standIn {
		var carried map[string]any
		if err := json.Unmarshal([]byte(item.Payload), &carried); err != nil {
			t.Fatal(err)
		}
		payload, _ := carried["payload"].(map[string]any)
		delete(payload, "body")
		payload["payload_omitted"] = true
		encoded, err := json.Marshal(carried)
		if err != nil {
			t.Fatal(err)
		}
		item.Payload = string(encoded)
	}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var sequence uint64
	for _, subject := range subjects {
		ack, err := eventStore.JS.Publish(subject, data)
		if err != nil {
			t.Fatalf("publish event %d on %s: %v", event.ID, subject, err)
		}
		sequence = max(sequence, ack.Sequence)
	}
	return sequence
}

func documentVersionEvent(t *testing.T, events []model.Event, artifactID string, number int) model.Event {
	t.Helper()
	for _, event := range events {
		payload, _ := event.Payload.(map[string]any)
		version, _ := payload["version"].(map[string]any)
		if event.Type == "artifact.version" && payload["artifact_id"] == artifactID && version["number"] == float64(number) {
			return event
		}
	}
	t.Fatalf("the event log holds no artifact.version of %s's version %d", artifactID, number)
	return model.Event{}
}

func awaitStandInStored(t *testing.T, eventStore *telemetrytest.Store, event model.Event, sequence uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the reader to acknowledge stream message %d, the stand-in of event %d, once its insert and every view under it returned", sequence, event.ID), func() (string, bool) {
		info, err := eventStore.JS.ConsumerInfo(testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable)
		if err != nil {
			t.Fatalf("read the reader's durable: %v", err)
		}
		return fmt.Sprintf("acknowledged to stream message %d", info.AckFloor.Stream), info.AckFloor.Stream >= sequence
	})
	read := fmt.Sprintf("SELECT count() FROM events.dispatch_events WHERE event_id = %d AND JSONExtractBool(payload, 'payload_omitted')", event.ID)
	testwait.Until(t, fmt.Sprintf("the stand-in of event %d to reach events.dispatch_events", event.ID), func() (string, bool) {
		got := eventStore.Query(t, telemetrytest.Admin, read)
		return got, got != "0"
	})
}

func storedBodyDigest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestADocumentsBodyAtEachVersionReadsFromTheStore(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.WithoutCI = true
	eventStore := telemetrytest.Start(t, options)
	eventStore.Migrate(t)
	eventStore.GrantReaders(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "PUB", "PRIV")
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, database, "make PRIV private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "PRIV", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "PRIV", model.ProjectPrivate, by)
		return err
	})
	documents, keys := map[string]string{}, map[string]string{}
	for _, project := range []string{"PUB", "PRIV"} {
		key := testserver.CreateProjectIssue(t, handler, project, "Goal check of "+project, "Spec.")
		created := apitest.UploadDocument(t, handler, "/api/v1/issues/"+key, "goal-check.md", goalCheckFirst)
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+key, "goal-check.md", goalCheckSecond)
		testserver.EditIssueDocument(t, handler, key, created.Artifact.Slug, []map[string]any{
			{"op": "replace", "find": "first day", "with": "first and second day"},
		})
		if fourth := apitest.UploadDocument(t, handler, "/api/v1/issues/"+key, "goal-check.md", goalCheckFourth); fourth.Version.Number != 4 {
			t.Fatalf("the fourth write of %s's document is version %d, want 4", project, fourth.Version.Number)
		}
		documents[project], keys[project] = created.Artifact.ID, key
	}
	events := dispatchLog(t, handler)
	third := documentVersionEvent(t, events, documents["PUB"], 3)
	fourth := documentVersionEvent(t, events, documents["PUB"], 4)
	awaitStandInStored(t, eventStore, third, publishDispatchEvent(t, eventStore, third, true))
	for _, event := range events {
		publishDispatchEvent(t, eventStore, event, false)
	}

	want := make([]string, 0, 3)
	bodies := map[int]string{}
	for number := 2; number <= 4; number++ {
		bodies[number] = testserver.VersionMarkdown(t, handler, documents["PUB"], number)
		want = append(want, fmt.Sprintf("%d\t%s\t%d\t%s", number, documents["PUB"], len(bodies[number]), storedBodyDigest(bodies[number])))
	}
	if bodies[4] == bodies[3] || strings.Replace(bodies[4], `kind="warning"`, `kind="note"`, 1) != bodies[3] {
		t.Fatalf("control: Dispatch reads version 3 as %q and version 4 as %q, want two bodies that differ in the callout's kind alone", bodies[3], bodies[4])
	}
	read := "SELECT version, artifact_id, length(body), hex(SHA256(body)) FROM events.artifact_versions_public WHERE project = 'PUB' AND issue_key = '" + keys["PUB"] + "' AND body_stored = 1 ORDER BY version"
	testwait.Until(t, keys["PUB"]+"'s three document versions to read from the public view with their bodies", func() (string, bool) {
		got := eventStore.Query(t, telemetrytest.Reader, read)
		return got, got == strings.Join(want, "\n")
	})
	if got := eventStore.Query(t, telemetrytest.Reader, "SELECT body FROM events.artifact_versions_public WHERE artifact_id = '"+documents["PUB"]+"' AND version = 4"); !strings.Contains(got, `kind=\"warning\"`) && !strings.Contains(got, `kind="warning"`) {
		t.Errorf("control: the stored body of version 4 is %q, want the callout of kind warning", got)
	}
	awaitStandInStored(t, eventStore, fourth, publishDispatchEvent(t, eventStore, fourth, true))
	for _, table := range []string{"dispatch_events", "artifact_version_rows"} {
		if err := eventStore.Client(telemetrytest.Admin).Exec(t.Context(), "OPTIMIZE TABLE events."+table+" FINAL"); err != nil {
			t.Fatalf("merge events.%s: %v", table, err)
		}
	}
	if got := eventStore.Query(t, telemetrytest.Reader, read); got != strings.Join(want, "\n") {
		t.Errorf("after a stand-in of version 3 before its whole copy, one of version 4 after it, and a merge of every part, the public view reads %q, want %q", got, strings.Join(want, "\n"))
	}
	if got := eventStore.Query(t, telemetrytest.Admin, fmt.Sprintf("SELECT toUInt8(JSONHas(payload, 'body')) FROM events.dispatch_events FINAL WHERE event_id = %d", fourth.ID)); got != "0" {
		t.Errorf("control: events.dispatch_events, which keeps the copy it took last, reads version 4's body_stored as %q after the merge, want 0, its stand-in", got)
	}

	stored := "SELECT count() FROM events.artifact_versions WHERE project = 'PRIV' AND artifact_id = '" + documents["PRIV"] + "' AND body_stored = 1"
	testwait.Until(t, keys["PRIV"]+"'s three document versions to reach the store", func() (string, bool) {
		got := eventStore.Query(t, telemetrytest.Admin, stored)
		return got, got == "3"
	})
	eventStore.AwaitLaterVisibilityWrite(t)
	if got := eventStore.Query(t, telemetrytest.Reader, "SELECT count() FROM events.artifact_versions_public WHERE project = 'PRIV' OR artifact_id = '"+documents["PRIV"]+"'"); got != "0" {
		t.Errorf("legion_reader reads %s versions of the private project's document from events.artifact_versions_public, want none", got)
	}
	if got := eventStore.Query(t, telemetrytest.Reader, "SELECT count() FROM events.dispatch_events_public WHERE position(payload, 'The goal holds') > 0 AND project != 'PUB'"); got != "0" {
		t.Errorf("legion_reader reads %s events of another project than PUB that carry the document's text, want none", got)
	}
}
