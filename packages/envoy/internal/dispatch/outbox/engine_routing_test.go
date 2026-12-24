package outbox

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const engineRoutingSubject = "notifications.dispatch.engine.TT.T-1.issue.labels_changed"
const engineRoutingPayload = `{"event_id":"dispatch-42","event_seq":7,"type":"issue.labels_changed","issue_key":"T-1","project":"TT","revision":3,"committed_at":"2026-01-01T00:00:00Z","run_epoch":1,"mode":"a1","mode_epoch":1,"payload":{"legion":true}}`

func engineRoutingFact() model.Event {
	return model.Event{
		ID: 42, Type: "issue.labels_changed", CreatedAt: fixtureTime,
		EngineIssueKey: new("T-1"), EngineProject: "TT", Engine: json.RawMessage(engineRoutingPayload),
		Actor: model.Actor{Kind: "session", ID: "session-a"}, Notify: true,
		Payload: map[string]any{"labels": []string{"owner-only-label"}},
	}
}

func sendEngineRoutingFact(t *testing.T, event model.Event, sender bus.Sender) outcome {
	t.Helper()
	item, err := envelope(event, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	batch := &batchEvent{
		pendingEvent: pendingEvent{event: event, owner: "ownerless-event:42", due: true, routing: routing{route: new("session:session-b")}},
		item:         item,
	}
	selected, err := selectEventDestinations(batch, &lookups{})
	if err != nil {
		t.Fatal(err)
	}
	batch.destinationsOf = selected.list
	chains := planChains([]*batchEvent{batch})
	deps := Deps{}
	sendChains(t.Context(), deps, unfenced{}, uuid.Nil, sender, chains, func(string) {})
	return deps.settleEvent(batch, false)
}

func TestOutboxOwnerlessEngineProjectionMatchesPublishedEnvelope(t *testing.T) {
	t.Parallel()
	fact := engineRoutingFact()
	publisher := &recordingPublisher{}
	out := sendEngineRoutingFact(t, fact, publisher)
	want := contracts.Envelope{
		Topic: engineRoutingSubject, Payload: engineRoutingPayload,
		EventID: "dispatch-42", Source: "dispatch", SourceEventID: "42", DedupeKey: "dispatch-42",
		TraceID: "dispatch-42", IssuedAt: fixtureTime.UnixMilli(),
	}
	if items := publisher.all(); len(items) != 1 || !reflect.DeepEqual(items[0], want) || out.state != published {
		t.Fatalf("planned sends = %+v, outcome = %+v; want only %+v", items, out, want)
	}
	item, subjects, err := Envelope(fact, "")
	if err != nil || !reflect.DeepEqual(item, want) || !slices.Equal(subjects, []string{engineRoutingSubject}) {
		t.Fatalf("Envelope = %+v on %v, err %v; want only %+v", item, subjects, err, want)
	}
}

func TestOutboxMissingEngineProjectionIsRefused(t *testing.T) {
	t.Parallel()
	fact := engineRoutingFact()
	fact.Engine = nil
	publisher := &recordingPublisher{}
	out := sendEngineRoutingFact(t, fact, publisher)
	if items := publisher.all(); len(items) != 0 || out.state != published || len(out.refused) != 1 || out.refused[0].subject != engineRoutingSubject {
		t.Fatalf("planned sends = %+v, outcome = %+v; want no send and one refusal on %s", items, out, engineRoutingSubject)
	}
	item, subjects, err := Envelope(fact, "")
	if !errors.Is(err, bus.ErrRefused) || len(subjects) != 0 || !reflect.DeepEqual(item, contracts.Envelope{}) {
		t.Fatalf("Envelope = %+v on %v, err %v; want a refusal without an envelope", item, subjects, err)
	}
}

func TestOutboxLegacyEnvelopeDoesNotAdvertiseEngineSubject(t *testing.T) {
	t.Parallel()
	fact := engineRoutingFact()
	fact.IssueKey, fact.Project, fact.EngineIssueKey = fact.EngineIssueKey, "TT", nil
	item, subjects, err := Envelope(fact, "")
	want := []string{
		"notifications.dispatch.issue.T-1.issue.labels_changed",
		"notifications.dispatch.issue.TT.T-1.issue.labels_changed",
	}
	if err != nil || !slices.Equal(subjects, want) || item.Topic != want[0] || item.SourceSession != "session-a" {
		t.Fatalf("Envelope = %+v on %v, err %v; want legacy envelope for %v", item, subjects, err, want)
	}
}

func TestOutboxRefusedEngineProjectionDoesNotSendStandIn(t *testing.T) {
	t.Parallel()
	const legacy = "notifications.dispatch.issue.T-1.issue.labels_changed"
	const project = "notifications.dispatch.issue.TT.T-1.issue.labels_changed"
	fact := engineRoutingFact()
	fact.IssueKey, fact.Project, fact.EngineIssueKey = fact.EngineIssueKey, "TT", nil
	fact.Notify = false
	publisher := &refusingPublisher{refuse: engineRoutingSubject, fail: legacy, failure: bus.ErrTooLarge, attempts: map[string]int{}}
	out := sendEngineRoutingFact(t, fact, publisher)
	attempts, accepted := publisher.snapshot()
	if attempts[engineRoutingSubject] != 1 || attempts[legacy] != 2 || attempts[project] != 1 || len(attempts) != 3 {
		t.Fatalf("publish attempts = %v; want one engine, two legacy issue, and one project issue attempt", attempts)
	}
	if out.state != published || len(out.refused) != 2 || !slices.Equal(accepted, []string{project}) {
		t.Fatalf("accepted = %v, outcome = %+v; want project issue send and two terminal refusals", accepted, out)
	}
}
