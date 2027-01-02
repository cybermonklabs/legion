package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnIntentSentThroughTheRoleServiceHasNoBusTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		published bool
	}{
		{"through the role service", false},
		{"through the role service, beside a publish that the bus acknowledged", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			event := eventCreated(1, begin)
			delivery.Heard(commitNotice(begin, event))
			intent := model.DeliveryIntent{ID: "intent", Target: "role:reviewer", EventID: new(int64(1)), EventCreatedAt: &event.event.CreatedAt}
			rig.deps.Intents = func(ctx context.Context, _ model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
				if err := turn.Await(ctx); err != nil {
					return model.IntentOutcome{}, err
				}
				fake.Advance(3 * time.Second)
				fence.Delivered(sendRoleForward)
				fence.TakenByRoleService()
				return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
			}
			sender := newTimedSender(fake)
			chains := []*chain{timedChain("T-1", destination{subject: intentSubject(intent.ID), intent: &intent}, event)}
			topic := contracts.DispatchIssueSubject("TT", "T-1", "message.created")
			if row.published {
				chains = append(chains, timedChain("T-1", destination{subject: topic}, event))
			}
			done := runChains(rig.deps, sender, chains)
			if row.published {
				testwait.Receive(t, "the publish to be sent", sender.sent)
				sender.acknowledge(t, topic)
			}
			testwait.Receive(t, "the intent's relay to settle", done)
			rig.deps.observePublished([]*batchEvent{event}, closedEvents{ids: []int64{1}}, sender)
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != 1 {
				t.Errorf("%v events are counted as untimed, want 1", got)
			}
			if got := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`); got != 0 {
				t.Errorf("%v events are observed, want none", got)
			}
			if got := metricValue(t, rig.registry, SendTimeMetric+`_count{destination="role_forward"}`); got != 1 {
				t.Errorf("%v sends to the role are timed from the event's creation, want 1", got)
			}
		})
	}
}
