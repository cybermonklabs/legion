package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The Legion daemon's attestation write that sets an attestation's fact appends one
// attestation.recorded, a record as step.recorded is (INFRA-979 plan row 75): a row no issue owns,
// at seq 0, which goes out once, on its record subject alone,
// notifications.dispatch.record.<PROJECT>.<KEY>.attestation.recorded, though the issue has a
// route, quiet and notifying nobody. The event it carries states the issue as issue_key and
// project and carries the attestation as the route wrote it, with a summary naming the attesting
// step, the attested task and the verdict; Envelope rebuilds the message from the event as the
// event store's route does. The publisher records what it is handed, so no bus is started.
func TestAnAttestationRecordGoesOutQuietOnItsRecordSubjectAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:tester"
	seedIssue(t, database, recordIssueKey, &route)
	recordWrite(t, answerRoute(t, database, broker), "/api/v1/issues/"+recordIssueKey+"/attestations/1/a/c/1", map[string]any{
		"step": recordStepID, "entry": 1, "attempt": 1, "source_head": strings.Repeat("a", 40),
		"read_head": strings.Repeat("c", 40), "verdict": "pass",
	})
	recorded := recordRowsOf(t, database, recordIssueKey)
	if len(recorded) != 1 || recorded[0].typ != "attestation.recorded" || recorded[0].issue != nil || recorded[0].seq != 0 {
		t.Fatalf("the attestation write appended %+v, want one attestation.recorded no issue owns at seq 0", recorded)
	}

	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
	subject := contracts.DispatchRecordSubject("TT", recordIssueKey, "attestation.recorded")
	items := publisher.all()
	if len(items) != 1 || items[0].Topic != subject {
		topics := make([]string, 0, len(items))
		for _, item := range items {
			topics = append(topics, item.Topic)
		}
		t.Fatalf("the outbox published on %v, want %s alone", topics, subject)
	}
	published := readEventRow(t, database, recorded[0].id)
	if published.publishedAt == nil || !slices.Equal(published.destinations, []string{subject}) {
		t.Fatalf("the record has published_at %v and published_destinations %v, want it published to %s alone",
			published.publishedAt, published.destinations, subject)
	}
	envelope := items[0]
	var event struct {
		IssueKey *string        `json:"issue_key"`
		Project  string         `json:"project"`
		Seq      int            `json:"seq"`
		Type     string         `json:"type"`
		Notify   bool           `json:"notify"`
		Quiet    bool           `json:"quiet"`
		Payload  map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		t.Fatalf("decode the event: %v", err)
	}
	if event.IssueKey == nil || *event.IssueKey != recordIssueKey || event.Project != "TT" || event.Seq != 0 ||
		event.Type != "attestation.recorded" || event.Notify || !event.Quiet {
		t.Fatalf("the event is %+v, want a quiet attestation.recorded of %s in project TT at seq 0 that notifies nobody", event, recordIssueKey)
	}
	if event.Payload["issue"] != recordIssueKey || event.Payload["task"] != "a" || event.Payload["attester"] != "c" ||
		event.Payload["step"] != recordStepID || event.Payload["verdict"] != "pass" || event.Payload["read_head"] != strings.Repeat("c", 40) {
		t.Fatalf("the event carries %v, want the attestation c gave on a at its step", event.Payload)
	}
	if summary := recordIssueKey + " attestation recorded: c step 1 on a: pass"; envelope.PayloadSummary != summary {
		t.Fatalf("the summary is %q, want %q", envelope.PayloadSummary, summary)
	}
	var carried model.Event
	if err := json.Unmarshal([]byte(envelope.Payload), &carried); err != nil {
		t.Fatalf("decode the event as a model.Event: %v", err)
	}
	rebuilt, subjects, err := Envelope(carried, "")
	if err != nil || !reflect.DeepEqual(rebuilt, envelope) || !slices.Equal(subjects, []string{subject}) {
		t.Fatalf("Envelope of the event answers %+v (%v) on %v, want the envelope published on %s alone", rebuilt, err, subjects, subject)
	}
}
