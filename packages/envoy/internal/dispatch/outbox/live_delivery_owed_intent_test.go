package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type publisherWithWait struct {
	*acknowledgingPublisher
	during func()
}

func (p *publisherWithWait) WindowUntil(func() time.Time) bus.Sender { return p }

func (p *publisherWithWait) PublishAsync(item contracts.Envelope) <-chan error {
	p.during()
	return p.acknowledgingPublisher.PublishAsync(item)
}

func TestAnEventIsNotTimedWhileAnIntentOfItIsPendingAtItsRecord(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		eventType string
		before    []string
		while     string
		untimed   float64
	}{
		{"a notice of an accepted report", "workflow.report.accepted", []string{model.IntentPending}, "", 1},
		{"a Retry committed while the batch waits for the bus", "message.created", []string{model.IntentFailed}, model.IntentPending, 1},
		{"a Retry committed and sent while the batch waits for the bus", "message.created", []string{model.IntentFailed}, model.IntentSent, 1},
		{"a Retry of an edited-in mention, on a comment written with none", "comment.created", nil, model.IntentPending, 1},
		{"an accepted report with no notice", "workflow.report.accepted", nil, "", 0},
		{"a message sent before this batch, and no Retry", "message.created", []string{model.IntentSent}, "", 0},
		{"a Retry sent before this batch", "message.created", []string{model.IntentFailed, model.IntentSent}, "", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			fake := clocktest.New(time.Now().Truncate(time.Microsecond))
			registry, counter := publishedCounter()
			broker := events.NewBroker()
			delivery := events.NewLiveDelivery(registry, fake)
			broker.TimeDeliveries(delivery)
			post := uuid.NewString()
			var payload any = report.Wake{Receipt: "R-1"}
			if test.eventType == "message.created" {
				payload = model.MessageEventPayload{Message: model.Message{ID: post, IssueKey: new("T-1"), Target: new("session:s1"), Body: "timed"}}
			}
			if test.eventType == "comment.created" {
				payload = model.CommentEventPayload{Comment: model.Comment{ID: post, IssueKey: new("T-1"), Body: "timed"}}
			}
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: test.eventType, Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: payload,
			})
			broker.Committed(event)
			delivery.SendLast(ctx, commitTimesTo{delivery})
			kind := "message"
			if test.eventType == "comment.created" {
				kind = "comment"
			}
			write := func(attempt int, state string) {
				if state == "" {
					return
				}
				if _, err := database.Pool.Exec(ctx, `
					insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, dedupe_id, state, settled_at)
					values ($6, $1, 'session:s1', $2, $3, 'T-1', $4, 's1', 'direct', 'steer', 'timed', $5, case when $5 <> 'pending' then now() end)
				`, post, attempt, event.ID, event.Seq, state, kind); err != nil {
					t.Errorf("write attempt %d of the intent: %v", attempt, err)
				}
			}
			for i, state := range test.before {
				write(i+1, state)
			}
			fake.Advance(3 * time.Second)
			sent := 0
			publisher := &publisherWithWait{newAcknowledgingPublisher(fake), func() {
				if sent++; sent == 1 {
					write(len(test.before)+1, test.while)
				}
			}}

			holding(t, Deps{
				Store: database, Publisher: publisher, Broker: broker, EventsPublished: counter, clock: fake.Now,
			}).scan(ctx, unfenced{})

			if publishedAt(t, database, event.ID) == nil {
				t.Fatal("the event is not recorded as published")
			}
			if sent == 0 {
				t.Fatal("the batch sent nothing for the event")
			}
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != test.untimed {
				t.Errorf("%v events are counted as untimed, want %v", got, test.untimed)
			}
			if got := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`); got != 1-test.untimed {
				t.Errorf("%v events are observed, want %v", got, 1-test.untimed)
			}
		})
	}
}
