package outbox

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARecordAnswersTheEventsItClosed(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		holdLost bool
		want     []int
	}{
		{"under the process's own hold", false, []int{0, 1}},
		{"after another process took the hold", true, []int{0}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			broker := events.NewBroker()
			var ids []int64
			for range 4 {
				ids = append(ids, appendIssueMessage(t, database, broker).ID)
			}
			if _, err := database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, ids[2]); err != nil {
				t.Fatalf("record event %d before the batch does: %v", ids[2], err)
			}
			deps := Deps{Store: database}
			holder := holding(t, deps).instance
			if test.holdLost {
				holdRow(t, database, uuid.New())
			}

			reached := []string{laneStateTopic("T-1")}
			holds, closed, err := recordBatch(ctx, deps, []outcome{
				{id: ids[0], state: published, reached: reached},
				{id: ids[1], state: published, reached: reached, batched: reached},
				{id: ids[2], state: published, reached: reached},
				{id: ids[3], state: backedOff, reached: reached, attempts: 1, failure: "a second send failed", delay: new(time.Minute)},
			}, holder, graphWrite{})
			if err != nil || holds == test.holdLost {
				t.Fatalf("record the batch: holds %v, %v", holds, err)
			}
			var want []int64
			for _, index := range test.want {
				want = append(want, ids[index])
			}
			slices.Sort(closed)
			if !slices.Equal(closed, want) {
				t.Errorf("the record of events %v answers that it closed %v, want %v", ids, closed, want)
			}
		})
	}
}

func TestTheBusPathHoldsTheEventsThisRecordMarkedPublished(t *testing.T) {
	t.Parallel()
	both := func(earlier, later int64) events.GroupTimes {
		return events.GroupTimes{Timed: 2, TimedIDs: []int64{earlier, later}, Slowest: 20 * time.Second, SlowestID: earlier}
	}
	laterAlone := func(_, later int64) events.GroupTimes {
		return events.GroupTimes{Timed: 1, TimedIDs: []int64{later}, Slowest: 3 * time.Second, SlowestID: later}
	}
	neither := func(int64, int64) events.GroupTimes { return events.GroupTimes{} }
	for _, test := range []struct {
		name           string
		holdLost       bool
		recordedBefore int
		want           func(earlier, later int64) events.GroupTimes
		sum            float64
	}{
		{"both under the process's own hold", false, 0, both, 23},
		{"both after another process took the hold", true, 0, both, 23},
		{"the later one, another record having marked the earlier", false, 1, laterAlone, 3},
		{"the later one after another process took the hold and recorded the earlier", true, 1, laterAlone, 3},
		{"neither, another process having taken the hold and recorded both", true, 2, neither, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
			fake := clocktest.New(begin)
			registry, counter := publishedCounter()
			broker := events.NewBroker()
			delivery := events.NewLiveDelivery(registry, fake)
			broker.TimeDeliveries(delivery)
			written := []model.Event{appendIssueMessage(t, database, broker), appendIssueMessage(t, database, broker)}
			delivery.Heard(commitNotice(begin, written[0]))
			delivery.Heard(commitNotice(begin.Add(17*time.Second), written[1]))
			fake.Advance(20 * time.Second)

			deps := Deps{Store: database, Publisher: newAcknowledgingPublisher(fake), Broker: broker, EventsPublished: counter, clock: fake.Now}
			deps.lanes = newLanes(func() {})
			holder := holding(t, deps).instance
			pending, stopped, _, err := readBatch(ctx, deps, holder)
			if err != nil || stopped || len(pending) != 2 {
				t.Fatalf("the batch read %d events, stopped = %v, %v, want both events", len(pending), stopped, err)
			}
			if test.holdLost {
				holdRow(t, database, uuid.New())
			}
			for _, event := range written[:test.recordedBefore] {
				if _, err := database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, event.ID); err != nil {
					t.Fatalf("record event %d before the batch does: %v", event.ID, err)
				}
			}
			result, err := publishBatch(ctx, deps, unfenced{}, holder, pending, false)
			if err != nil {
				t.Fatalf("publish the batch: %v", err)
			}

			for _, event := range written {
				if publishedAt(t, database, event.ID) == nil {
					t.Fatalf("event %d is not recorded as published", event.ID)
				}
			}
			var got events.GroupTimes
			result.acknowledged.Then(func(times events.GroupTimes) { got = times })
			delivery.SendLast(ctx, nil)
			want := test.want(written[0].ID, written[1].ID)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the batch's deliveries are reported as %+v, want %+v", got, want)
			}
			if timed := eventSets(t, writtenFields(result, got))["timed_ids"]; !slices.Equal(timed, want.TimedIDs) {
				t.Errorf("the line times events %v, want %v", timed, want.TimedIDs)
			}
			if counted := publishedTotal(t, registry); counted != float64(want.Timed) {
				t.Errorf("the batch counted %v events published, want %v", counted, want.Timed)
			}
			if sum := metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`); sum != test.sum {
				t.Errorf("the histogram holds %v s, want %v: the earlier took 20 s and the later 3 s", sum, test.sum)
			}
			if untimed := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); untimed != 0 {
				t.Errorf("%v events that the bus answered are counted as untimed, want 0", untimed)
			}
		})
	}
}

func TestABatchTimesAnIntentToItsAnswerAndNotToItsSettlement(t *testing.T) {
	t.Parallel()
	for _, state := range []string{model.IntentRefused, model.IntentSent} {
		t.Run("the second intent settles "+state+" with no send", func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
			fake := clocktest.New(begin)
			registry, counter := publishedCounter()
			broker := events.NewBroker()
			delivery := events.NewLiveDelivery(registry, fake)
			broker.TimeDeliveries(delivery)
			targeted := func() model.Event {
				return appendEvent(t, database, broker, model.Event{
					IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Target: new("session:s1"), Body: "timed"},
				})
			}
			sent, silent := targeted(), targeted()
			topics := []string{laneStateTopic("T-1"), contracts.DispatchIssueSubject("TT", "T-1", "message.created")}
			if _, err := database.Pool.Exec(ctx, `update events set published_destinations = $2 where id = $1`, silent.ID, topics); err != nil {
				t.Fatalf("record the second event's topics as reached by an earlier batch: %v", err)
			}
			for _, event := range []model.Event{sent, silent} {
				delivery.Heard(commitNotice(begin, event))
				if _, err := database.Pool.Exec(ctx, `
					insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, connected_only, dedupe_id, state)
					values ('message', gen_random_uuid(), 'session:s1', 1, $1::bigint, 'T-1', $2, 's1', 'direct', 'steer', false, 'timed-' || $1::bigint, 'pending')
				`, event.ID, event.Seq); err != nil {
					t.Fatalf("write the intent of event %d: %v", event.ID, err)
				}
			}

			publisher := newAcknowledgingPublisher(fake)
			publisher.sent = make(chan struct{}, 16)
			var mu sync.Mutex
			relayed := map[int64]int{}
			outbox := holding(t, Deps{
				Store: database, Publisher: publisher, Broker: broker, EventsPublished: counter, clock: fake.Now,
				Intents: func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
					mu.Lock()
					relayed[*intent.EventID]++
					mu.Unlock()
					if err := turn.Await(ctx); err != nil {
						return model.IntentOutcome{}, err
					}
					if *intent.EventID == silent.ID {
						return model.IntentOutcome{Settled: true, State: state, Unsent: true}, nil
					}
					for range topics {
						select {
						case <-publisher.sent:
						case <-ctx.Done():
							return model.IntentOutcome{}, ctx.Err()
						}
					}
					fake.Advance(time.Second)
					fence.Delivered(sendSession)
					fence.Answered()
					fake.Advance(20 * time.Second)
					return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
				},
			})
			outbox.scan(ctx, unfenced{})

			for _, event := range []model.Event{sent, silent} {
				if publishedAt(t, database, event.ID) == nil || relayed[event.ID] != 1 {
					t.Fatalf("event %d: published_at %v after %d relays of its intent, want it published after one",
						event.ID, publishedAt(t, database, event.ID), relayed[event.ID])
				}
			}
			if more := len(publisher.sent); more != 0 {
				t.Fatalf("the batch made %d topic sends beyond the first event's %d", more, len(topics))
			}
			count := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`)
			if sum := metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`); count != 1 || sum != 1 {
				t.Errorf("%v events of %v s in all are observed, want the first alone, answered at 1 s", count, sum)
			}
			if untimed := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); untimed != 1 {
				t.Errorf("%v events are counted as untimed, want the second alone", untimed)
			}
		})
	}
}
