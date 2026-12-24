package outbox

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const engineRoutingSubject = "notifications.dispatch.engine.TT.T-1.issue.labels_changed"

func writeInternalEngineFact(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `select record_engine_event(null, $1, null, null, 'issue.labels_changed',
		'{"run_epoch":1,"mode":"a1","mode_epoch":1,"payload":{"legion":true}}')->>'event_id'`, issue).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func enginePublished(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	var published bool
	if err := database.Pool.QueryRow(t.Context(), `select published_at is not null from engine_events where event_id=$1`, id).Scan(&published); err != nil {
		t.Fatal(err)
	}
	return published
}

func TestEngineOutboxOrdersRetriesByProjectSequence(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	first := writeInternalEngineFact(t, database, "T-1")
	second := writeInternalEngineFact(t, database, "T-1")
	var oldCandidates int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where published_at is null
		and (payload->>'pending') is distinct from 'true'`).Scan(&oldCandidates); err != nil || oldCandidates != 0 {
		t.Fatalf("old outbox candidates = %d, want none (%v)", oldCandidates, err)
	}
	publisher := &refusingPublisher{fail: engineRoutingSubject, failure: errors.New("temporary failure"), attempts: map[string]int{}}
	o := holding(t, Deps{Store: database, Publisher: publisher})
	pass := func() { o.publishEngineFacts(t.Context(), unfenced{}) }
	pass()
	tries, _ := publisher.snapshot()
	if tries[engineRoutingSubject] != 1 || enginePublished(t, database, first) || enginePublished(t, database, second) {
		t.Fatalf("the first failure let the second fact pass: attempts %v", tries)
	}
	if _, err := database.Pool.Exec(t.Context(), `update engine_events set next_attempt_at=now()+interval '1 hour' where event_id=$1`, first); err != nil {
		t.Fatal(err)
	}
	pass()
	tries, _ = publisher.snapshot()
	if tries[engineRoutingSubject] != 1 {
		t.Fatalf("a later fact passed its backed-off predecessor: attempts %v", tries)
	}
	publisher.allow()
	if _, err := database.Pool.Exec(t.Context(), `update engine_events set next_attempt_at=now() where event_id=$1`, first); err != nil {
		t.Fatal(err)
	}
	pass()
	pass()
	pass()
	if len(publisher.items) != 2 || publisher.items[0].EventID != first || publisher.items[1].EventID != second {
		t.Fatalf("engine settlements published %+v, want %s then %s exactly once", publisher.items, first, second)
	}
	for _, got := range publisher.items {
		want := contracts.Envelope{
			Topic: engineRoutingSubject, Payload: got.Payload, IssuedAt: got.IssuedAt,
			EventID: got.EventID, Source: "dispatch", SourceEventID: strings.TrimPrefix(got.EventID, "dispatch-"),
			DedupeKey: got.EventID, TraceID: got.EventID,
		}
		if !reflect.DeepEqual(got, want) || !enginePublished(t, database, got.EventID) {
			t.Fatalf("published engine envelope %+v, want %+v with a durable settlement", got, want)
		}
	}
}

func TestOutboxRefusedEngineProjectionDoesNotSendStandIn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	id := writeInternalEngineFact(t, database, "T-1")
	publisher := &refusingPublisher{fail: engineRoutingSubject, failure: bus.ErrTooLarge, attempts: map[string]int{}}
	o := holding(t, Deps{Store: database, Publisher: publisher})
	o.publishEngineFacts(t.Context(), unfenced{})
	o.publishEngineFacts(t.Context(), unfenced{})
	attempts, topics := publisher.snapshot()
	if len(topics) != 0 || attempts[engineRoutingSubject] != 1 || !enginePublished(t, database, id) {
		t.Fatalf("terminal refusal sent a stand-in or retried: topics %v, attempts %v", topics, attempts)
	}
}

func TestOutboxLegacyEnvelopeDoesNotAdvertiseEngineSubject(t *testing.T) {
	t.Parallel()
	fact := model.Event{ID: 42, Type: "issue.labels_changed", CreatedAt: fixtureTime,
		IssueKey: new("T-1"), Project: "TT", Payload: map[string]any{"labels": []string{"owner-only-label"}}}
	item, subjects, err := Envelope(fact, "")
	if err != nil || len(subjects) != 2 || subjects[0] != "notifications.dispatch.issue.T-1.issue.labels_changed" ||
		subjects[1] != "notifications.dispatch.issue.TT.T-1.issue.labels_changed" || !strings.Contains(item.Payload, "owner-only-label") {
		t.Fatalf("legacy envelope %+v, subjects %v, error %v", item, subjects, err)
	}
}
