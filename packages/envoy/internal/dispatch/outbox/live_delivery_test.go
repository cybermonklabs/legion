package outbox

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// An event whose sends the bus answers 12 s after its commit is observed once on the bus path, at 12 s
// though its transaction began an hour before, when the outbox records it as published and not before.
// One recorded as published in a batch that had nothing left to send is counted as untimed instead.
func TestAPublishedEventIsTimedFromItsCommitToTheBusesAnswer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	fake := clocktest.New(time.Now())
	registry := metrics.New()
	broker := events.NewBroker()
	delivery := events.NewLiveDelivery(registry, fake)
	broker.TimeDeliveries(delivery)
	publisher := &heldPublisher{}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "slow"},
	})
	if _, err := database.Pool.Exec(context.Background(), `update events set created_at = created_at - interval '1 hour' where id = $1`, event.ID); err != nil {
		t.Fatalf("age the event: %v", err)
	}
	delivery.Heard(fmt.Sprintf("[[%d,%d]]", fake.Now().UnixMicro(), event.ID))
	run := func(publisher *heldPublisher) (stop func()) {
		return sync.OnceFunc(runOn(t, New(withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, clock: fake.Now}))))
	}
	stop := run(publisher)
	defer stop()

	waitFor(t, "the event's sends made and held unanswered", func() bool { return len(publisher.sent()) > 0 })
	fake.Advance(12 * time.Second)
	bucket := func(le string) float64 {
		return metricValue(t, registry, events.LiveDeliveryMetric+`_bucket{path="bus",le="`+le+`"}`)
	}
	if got := bucket("+Inf"); got != 0 {
		t.Fatalf("the event was observed %v times before the bus answered", got)
	}
	answered := 0
	waitFor(t, "the event marked published once its sends were answered", func() bool {
		sent := len(publisher.sent())
		publisher.accept(answered, sent)
		answered = sent
		return publishedAt(t, database, event.ID) != nil
	})
	waitFor(t, "the published event's observation", func() bool { return bucket("+Inf") > 0 })
	if all, at, under := bucket("+Inf"), bucket("15"), bucket("10"); all != 1 || at != 1 || under != 0 {
		t.Errorf("%v observations, %v within 15 s and %v within 10 s, want one at 12 s", all, at, under)
	}

	untimed := func() float64 {
		return metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`)
	}
	if got := untimed(); got != 0 {
		t.Fatalf("%v events are counted as untimed before any batch had nothing to send", got)
	}
	stop()
	if _, err := database.Pool.Exec(context.Background(), `update events set published_at = null, owed_keys = null, next_attempt_at = null where id = $1`, event.ID); err != nil {
		t.Fatalf("owe the event's record again: %v", err)
	}
	idle := &heldPublisher{}
	defer run(idle)()
	waitFor(t, "the event with nothing left to send marked published", func() bool { return publishedAt(t, database, event.ID) != nil })
	waitFor(t, "the event with nothing left to send counted as untimed", func() bool { return untimed() > 0 })
	if sent, got := idle.sent(), untimed(); len(sent) != 0 || got != 1 || bucket("+Inf") != 1 {
		t.Errorf("sends %v, %v untimed and %v observed, want no send, 1 and 1", sent, got, bucket("+Inf"))
	}
}
