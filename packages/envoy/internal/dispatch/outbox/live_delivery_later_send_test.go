package outbox

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type laneOf struct {
	KeptLaneReader
	data []byte
}

func (laneOf) ReadKeptRoleCursor(context.Context, string) (bus.StoredKeptRoleCursor, error) {
	return bus.StoredKeptRoleCursor{}, nil
}

func (l laneOf) NextKeptMessage(_ context.Context, _ string, _ uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	return bus.StoredMessage{Sequence: 1, Data: l.data}, searched, nil
}

func TestAKeptCopyHandedOverIsTimedToItsHandover(t *testing.T) {
	t.Parallel()
	const role = "reviewer"
	for _, row := range []struct {
		name       string
		handedOver bool
		want       float64
	}{
		{"a session claimed the role while the copy was kept", true, 9},
		{"no lane reader, so the copy stays kept", false, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			begin := time.Now().Truncate(time.Microsecond)
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			event := eventCreated(1, begin)
			event.item.Topic = contracts.RoleTopicPrefix + role
			delivery.Heard(commitNotice(begin, event))
			deps := withHeldRoles(rig.deps)
			if row.handedOver {
				data, err := json.Marshal(event.item)
				if err != nil {
					t.Fatal(err)
				}
				deps.KeptLanes = laneOf{data: data}
			}
			sender := newTimedSender(fake)
			done := runChains(deps, sender, []*chain{timedChain("T-1", destination{
				subject: contracts.RoleTopicPrefix + role, role: role, forward: &roleForward{keptFor: role},
			}, event)})
			kept := testwait.Receive(t, "the keep to be sent", sender.sent)
			fake.Advance(2 * time.Second)
			sender.acknowledge(t, kept)
			if row.handedOver {
				forwarded := testwait.Receive(t, "the copy to be handed over", sender.sent)
				if forwarded != contracts.LegacyAgentSubject(roleHolder) {
					t.Fatalf("the second send is to %s, want the role's holder", forwarded)
				}
				fake.Advance(7 * time.Second)
				sender.acknowledge(t, forwarded)
			}
			testwait.Receive(t, "the chain to end", done)
			rig.deps.observePublished([]*batchEvent{event}, closedEvents{ids: []int64{1}}, sender)
			sum, count := metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`), metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`)
			if count != 1 || sum != row.want {
				t.Errorf("%v deliveries of %v s in all are observed, want one of %v s: the bus acknowledged the event's last send then", count, sum, row.want)
			}
		})
	}
}

func TestAnIntentSentThroughTheRoleServiceHasNoBusTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		service, published bool
		untimed            float64
	}{
		{"through the role service", true, false, 1},
		{"through the role service, beside a publish that the bus acknowledged", true, true, 1},
		{"through the listener", false, false, 0},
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
				if row.service {
					fence.TakenByRoleService()
				}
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
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != row.untimed {
				t.Errorf("%v events are counted as untimed, want %v", got, row.untimed)
			}
			if got := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`); got != 1-row.untimed {
				t.Errorf("%v events are observed, want %v", got, 1-row.untimed)
			}
			if got := metricValue(t, rig.registry, SendTimeMetric+`_count{destination="role_forward"}`); got != 1 {
				t.Errorf("%v sends to the role are timed from the event's creation, want 1", got)
			}
		})
	}
}
