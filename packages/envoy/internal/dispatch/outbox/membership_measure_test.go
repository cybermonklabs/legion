package outbox

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPublishedMembershipRequiresEveryNeededAcknowledgement(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name        string
		kind        string
		state       string
		delivered   bool
		besideKnown bool
		launchAhead bool
		want        string
		observed    float64
		sum         float64
		untimed     float64
	}{
		{"another sender sent it", "relay", model.IntentSent, false, false, false, "unacked_ids", 0, 0, 1},
		{"another sender sent it beside an ACK", "relay", model.IntentSent, false, true, false, "unacked_ids", 0, 0, 1},
		{"another sender queued it", "relay", model.IntentQueued, false, false, false, "unacked_ids", 0, 0, 1},
		{"another sender queued it beside an ACK", "relay", model.IntentQueued, false, true, false, "unacked_ids", 0, 0, 1},
		{"another sender kept it", "relay", model.IntentKept, false, false, false, "unacked_ids", 0, 0, 1},
		{"another sender kept it beside an ACK", "relay", model.IntentKept, false, true, false, "unacked_ids", 0, 0, 1},
		{"an earlier failure settled", "relay", model.IntentFailed, false, false, false, "unacked_ids", 0, 0, 1},
		{"an earlier failure settled beside an ACK", "relay", model.IntentFailed, false, true, false, "unacked_ids", 0, 0, 1},
		{"a refusal settled", "relay", model.IntentRefused, false, false, false, "unacked_ids", 0, 0, 1},
		{"a refusal settled beside an ACK", "relay", model.IntentRefused, false, true, false, "unacked_ids", 0, 0, 1},
		{"an empty relay state", "relay", "", false, false, false, "unacked_ids", 0, 0, 1},
		{"an empty relay state beside an ACK", "relay", "", false, true, false, "unacked_ids", 0, 0, 1},
		{"an unknown relay state", "relay", "future-state", false, false, false, "unacked_ids", 0, 0, 1},
		{"an unknown relay state beside an ACK", "relay", "future-state", false, true, false, "unacked_ids", 0, 0, 1},
		{"a skipped mention copy", "skipped", "", false, false, false, "unacked_ids", 0, 0, 1},
		{"a skipped mention copy beside an ACK", "skipped", "", false, true, false, "unacked_ids", 1, 2, 0},
		{"a role skip without historical proof", "role skip", "", false, false, false, "unacked_ids", 0, 0, 1},
		{"a role skip without historical proof beside an ACK", "role skip", "", false, true, false, "unacked_ids", 1, 2, 0},
		{"an earlier recorded destination", "prior", "", false, false, false, "unacked_ids", 0, 0, 1},
		{"an earlier recorded destination beside a later ACK", "prior", "", false, true, false, "timed_ids", 1, 2, 0},
		{"a destination with no send", "no send", "", false, false, false, "unacked_ids", 0, 0, 1},
		{"structurally no destination", "none", "", false, false, false, "no_send_ids", 0, 0, 1},
		{"a measured plain ACK", "known", "", false, false, false, "timed_ids", 1, 1, 0},
		{"a measured attribution move", "attribution move", "", false, false, false, "timed_ids", 1, 1, 0},
		{"a measured sent intent", "relay", model.IntentSent, true, false, false, "timed_ids", 1, 1, 0},
		{"a measured queued intent", "relay", model.IntentQueued, true, false, false, "timed_ids", 1, 1, 0},
		{"a measured kept intent", "relay", model.IntentKept, true, false, false, "timed_ids", 1, 1, 0},
		{"a measured intent launched ahead", "relay", model.IntentSent, true, false, true, "timed_ids", 1, 1, 0},
		{"an empty state after a measured send", "relay", "", true, false, false, "unacked_ids", 1, 1, 0},
		{"an unknown state after a measured send", "relay", "future-state", true, false, false, "unacked_ids", 1, 1, 0},
		{"a failed state after a measured send", "relay", model.IntentFailed, true, false, false, "unacked_ids", 1, 1, 0},
		{"a refused state after a measured send", "relay", model.IntentRefused, true, false, false, "unacked_ids", 1, 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			event := eventCreated(1, begin)
			delivery.Heard(commitNotice(begin, event.event))
			sender := newTimedSender(fake)
			fake.Advance(time.Second)
			switch row.kind {
			case "relay":
				intent := model.DeliveryIntent{
					ID: "measured", EventID: &event.event.ID, EventCreatedAt: &event.event.CreatedAt,
					PostKind: model.IntentPostComment, PostID: "comment", Target: "session:s1", Attempt: 1,
					Addressee: "s1", Reason: model.IntentReasonMention, DedupeID: "measured", State: model.IntentPending,
				}
				rig.deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
					if err := turn.Await(ctx); err != nil {
						return model.IntentOutcome{}, err
					}
					if intent.ID == "leading" {
						fence.Delivered(sendSession)
						return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
					}
					if row.delivered {
						fence.Delivered(sendSession)
					}
					return model.IntentOutcome{Settled: true, State: row.state, Unsent: !row.delivered}, nil
				}
				c := timedChain("T-1", destination{subject: intentSubject(intent.ID), intent: &intent}, event)
				if row.launchAhead {
					leading := eventCreated(2, begin)
					before := intent
					before.ID, before.EventID = "leading", &leading.event.ID
					first := timedChain("T-1", destination{subject: intentSubject(before.ID), intent: &before}, leading)
					first.sends = append(first.sends, c.sends...)
					c = first
				}
				testwait.Receive(t, "the measurement relay to finish", runChains(rig.deps, sender, []*chain{c}))
			case "skipped":
				event.sends = []*chainSend{{event: event, state: skipped}}
			case "role skip":
				event.sends = []*chainSend{{
					event: event, state: reached,
					dest: destination{subject: roleTopic, forward: &roleForward{skip: "the role's holder is the event's actor"}},
				}}
			case "prior":
				event.delivered = recordedSetOf([]string{laneStateTopic("T-1")})
			case "no send":
				event.destinationsOf = []destination{{subject: laneStateTopic("T-1")}}
			case "attribution move":
				event.event.Type = laneWakingType
			case "none", "known":
			default:
				t.Fatalf("unknown fixture kind %q", row.kind)
			}
			if row.besideKnown || row.kind == "known" || row.kind == "attribution move" {
				if row.besideKnown {
					fake.Advance(time.Second)
				}
				item := event.item
				item.Topic = laneStateTopic("T-1")
				event.sends = append(event.sends, &chainSend{
					event: event, dest: destination{subject: item.Topic}, state: reached, busAnswer: sender.PublishAsync(item),
				})
				sender.acknowledge(t, item.Topic)
			}
			batch := batchResult{closed: []int64{1}, acknowledged: delivery.Group()}
			batch.noSend = rig.deps.observePublished([]*batchEvent{event}, batch.closed, sender, batch.acknowledged)
			var reports []events.GroupTimes
			if !batch.acknowledged.Then(func(times events.GroupTimes) { reports = append(reports, times) }) {
				t.Fatal("the batch's delivery group refused its report")
			}
			delivery.SendLast(context.Background(), nil)
			if len(reports) != 1 {
				t.Fatalf("the delivery group reported %d times, want once", len(reports))
			}
			fields := writtenFields(batch, reports[0])
			if got, want := eventSets(t, fields), (map[string][]int64{row.want: {1}}); !reflect.DeepEqual(got, want) {
				t.Errorf("the sent-batch line names %v, want %v", got, want)
			}
			if row.want != "timed_ids" {
				if _, written := fields["max_commit_to_ack_ms"]; written {
					t.Error("the unmeasured event supplied a commit-to-ACK maximum")
				}
			}
			for _, metric := range []struct {
				series string
				want   float64
			}{
				{events.LiveDeliveryMetric + `_count{path="bus"}`, row.observed},
				{events.LiveDeliveryMetric + `_sum{path="bus"}`, row.sum},
				{events.LiveDeliveryUntimedMetric + `{path="bus",reason="no_bus_answer"}`, row.untimed},
			} {
				if got := metricValue(t, registry, metric.series); got != metric.want {
					t.Errorf("%s = %v, want %v", metric.series, got, metric.want)
				}
			}
		})
	}
}

func TestAnOmittedIntentCannotBecomeANoSendOrATimedEvent(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name        string
		state       string
		attempt     int
		waiting     bool
		ownerless   bool
		besideKnown bool
		report      bool
		later       bool
	}{
		{"already sent", model.IntentSent, 1, false, false, true, false, false},
		{"already refused", model.IntentRefused, 1, false, false, true, false, false},
		{"failed earlier", model.IntentFailed, 1, false, false, true, false, false},
		{"a retry", model.IntentPending, 2, false, false, true, false, false},
		{"waiting for a newer intent", model.IntentPending, 1, true, false, true, false, false},
		{"a later release's intent", model.IntentPending, 1, false, false, true, false, true},
		{"an unknown settled state", "future-state", 1, false, false, true, false, false},
		{"ownerless targeted message", model.IntentPending, 1, false, true, false, false, false},
		{"a notice on an accepted report", model.IntentPending, 1, false, false, true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			event := eventCreated(1, begin)
			event.owner = "T-1"
			event.event.Type = "message.created"
			event.event.Payload = map[string]any{"target": "session:s1"}
			if row.report {
				event.event.Type = report.Event
				event.event.Payload = map[string]any{"run": "run", "receipt": "receipt"}
			}
			event.item.Topic = laneStateTopic("T-1")
			if row.ownerless {
				event.owner = ""
			} else {
				found := &lookups{eventIntents: map[int64][]eventIntent{
					1: {{intent: model.DeliveryIntent{
						ID: "omitted", EventID: &event.event.ID, Target: "session:s1", Attempt: row.attempt, State: row.state,
					}, leftToLater: row.waiting, laterRelease: row.later}},
				}}
				selected, err := eventDestinations(event, found)
				if err != nil {
					t.Fatal(err)
				}
				event.destinationsOf = selected.list
			}
			if row.besideKnown {
				event.sends = []*chainSend{{
					event: event, state: reached, relayedAt: begin.Add(time.Second),
					dest: destination{subject: event.item.Topic},
				}}
			}
			delivery.Heard(commitNotice(begin, event.event))
			batch := batchResult{closed: []int64{1}, acknowledged: delivery.Group()}
			batch.noSend = rig.deps.observePublished([]*batchEvent{event}, batch.closed, nil, batch.acknowledged)
			var times events.GroupTimes
			batch.acknowledged.Then(func(result events.GroupTimes) { times = result })
			delivery.SendLast(t.Context(), nil)
			if got, want := eventSets(t, writtenFields(batch, times)), (map[string][]int64{"unacked_ids": {1}}); !reflect.DeepEqual(got, want) {
				t.Errorf("the omitted intent's event is in %v, want %v", got, want)
			}
			if got := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`); got != 0 {
				t.Errorf("the histogram holds %v deliveries, want 0", got)
			}
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != 1 {
				t.Errorf("the no_bus_answer counter holds %v events, want 1", got)
			}
		})
	}
}
