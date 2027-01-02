package outbox

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPublishedEventIsTimedFromItsCommitToTheBusesAnswer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	fake := clocktest.New(time.Now())
	registry := metrics.New()
	broker := events.NewBroker()
	delivery := events.NewLiveDelivery(registry, fake)
	broker.TimeDeliveries(delivery)
	publisher := &heldPublisher{clock: fake.Now, read: map[<-chan error]time.Time{}}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "slow"}},
	})
	if _, err := database.Pool.Exec(context.Background(), `update events set created_at = created_at - interval '1 hour' where id = $1`, event.ID); err != nil {
		t.Fatalf("age the event: %v", err)
	}
	delivery.Heard(fmt.Sprintf("[[%d,%d,%d]]", fake.Now().UnixMicro(), event.ID, event.CreatedAt.Add(-time.Hour).UnixMicro()))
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
	if _, err := database.Pool.Exec(context.Background(), `update event_delivery_state set published_at = null, owed_keys = null, next_attempt_at = null where id = $1`, event.ID); err != nil {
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

func TestAnExpiredCopysReceiptAndCommentShareOneCommitTime(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	kind, role := keptDeliveryKinds[0], "kept-delivery-timed"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, kind.post, role)
	kept := keepDelivery(t, rig, role, post)
	seedRoleAttempts(t, rig.database, post, role, roleAttempt{
		attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
		state: model.DeliveryStateQueued, failure: sqlNull,
	})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	expire(t, rig.client, role, kept)
	lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

	var second atomic.Int64
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	delivery := events.NewLiveDelivery(metrics.New(), clocktest.WithNow(clocktest.New(start), func() time.Time {
		return start.Add(time.Duration(second.Add(1)) * time.Second)
	}))
	rig.broker.TimeDeliveries(delivery)
	passExpiries(t, outbox)

	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	distinct := map[time.Time]bool{}
	for _, at := range times {
		distinct[at] = true
	}
	if len(times) < 2 || len(distinct) != 1 {
		t.Errorf("the attempt's receipt and the comment of one commit are timed %v, want at least two events at one time", times)
	}
}

type timedSender struct {
	bustest.NoBatches
	clock *clocktest.Fake
	sent  chan string

	mu   sync.Mutex
	held map[string][]chan error
	read map[<-chan error]time.Time
}

func newTimedSender(clock *clocktest.Fake) *timedSender {
	return &timedSender{clock: clock, sent: make(chan string, 16), held: map[string][]chan error{}, read: map[<-chan error]time.Time{}}
}

func (s *timedSender) take(subject string) <-chan error {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := make(chan error, 1)
	s.held[subject] = append(s.held[subject], answer)
	s.sent <- subject
	return answer
}

func (s *timedSender) acknowledge(t testing.TB, subject string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.held[subject]) == 0 {
		t.Fatalf("no send to %s is held", subject)
	}
	answer := s.held[subject][0]
	s.held[subject] = s.held[subject][1:]
	s.read[answer] = s.clock.Now()
	answer <- nil
}

func (s *timedSender) PublishAsync(item contracts.Envelope) <-chan error {
	return s.take(item.Topic)
}

func (s *timedSender) PublishStoredAsync(subject string, _ contracts.Envelope, _ string, _ *bus.KeptCopyIdentity) <-chan error {
	return s.take(subject)
}

func (s *timedSender) Request(subject string, _ contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return s.take(subject)
}

func (s *timedSender) Probe(time.Duration) error { return nil }

func (s *timedSender) AcknowledgedAt(answer <-chan error) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read[answer]
}

func timedChain(owner string, dest destination, owned ...*batchEvent) *chain {
	c := &chain{owner: owner}
	for _, event := range owned {
		send := &chainSend{event: event, dest: dest}
		event.sends = append(event.sends, send)
		c.sends = append(c.sends, send)
	}
	return c
}

func commitNotice(at time.Time, event *batchEvent) string {
	return fmt.Sprintf("[[%d,%d,%d]]", at.UnixMicro(), event.event.ID, event.event.CreatedAt.UnixMicro())
}

type acknowledgingPublisher struct {
	*recordingPublisher
	clock *clocktest.Fake

	reading sync.Mutex
	read    map[<-chan error]time.Time
}

func newAcknowledgingPublisher(clock *clocktest.Fake) *acknowledgingPublisher {
	return &acknowledgingPublisher{recordingPublisher: &recordingPublisher{}, clock: clock, read: map[<-chan error]time.Time{}}
}

func (p *acknowledgingPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (p *acknowledgingPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	p.reading.Lock()
	defer p.reading.Unlock()
	answer := p.recordingPublisher.PublishAsync(item)
	p.read[answer] = p.clock.Now()
	return answer
}

func (p *acknowledgingPublisher) Request(subject string, item contracts.Envelope, options bus.RequestOptions) <-chan error {
	p.reading.Lock()
	defer p.reading.Unlock()
	answer := p.recordingPublisher.Request(subject, item, options)
	p.read[answer] = p.clock.Now()
	return answer
}

func (p *acknowledgingPublisher) AcknowledgedAt(answer <-chan error) time.Time {
	p.reading.Lock()
	defer p.reading.Unlock()
	return p.read[answer]
}

func TestAnEventIsTimedToTheBusesReadOfItsLastAcknowledgement(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	topic, slowTopic := contracts.DispatchIssueSubject("TT", "T-1", "message.created"), contracts.DispatchIssueSubject("TT", "T-2", "message.created")
	const session = "notifications.agent.s1"
	type answer struct {
		subject string
		after   time.Duration
	}
	for _, row := range []struct {
		name    string
		chains  func(event *batchEvent) []*chain
		answers []answer
		want    float64
	}{
		{"a publish", func(event *batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: topic}, event)}
		}, []answer{{topic, 3 * time.Second}}, 3},
		{"a forward to a role's holder", func(event *batchEvent) []*chain {
			forward := &roleForward{holder: roleHolder, resolvedAt: begin}
			return []*chain{timedChain("T-1", destination{subject: roleTopic, role: "reviewer", forward: forward}, event)}
		}, []answer{{contracts.LegacyAgentSubject(roleHolder), 3 * time.Second}}, 3},
		{"a copy kept for a role", func(event *batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: roleTopic, role: "reviewer", forward: &roleForward{keptFor: "reviewer"}}, event)}
		}, []answer{{bus.KeptRoleSubject("reviewer"), 3 * time.Second}}, 3},
		{"an event of two chains", func(event *batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: topic}, event), timedChain("T-1", destination{subject: session}, event)}
		}, []answer{{session, 3 * time.Second}, {topic, 5 * time.Second}}, 5},
		{"a copy that Envoy is asked about first", func(event *batchEvent) []*chain {
			event.asksSessions = true
			return []*chain{timedChain("T-1", destination{subject: session}, event)}
		}, []answer{{session, 3 * time.Second}}, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			rig.deps.PrivateCopyRefusal = func(context.Context, string, string) (string, error) { return "", nil }
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			event := eventCreated(1, begin.Add(-time.Hour))
			delivery.Heard(commitNotice(begin, event))
			sender := newTimedSender(fake)
			chains := append([]*chain{timedChain("T-2", destination{subject: slowTopic}, eventCreated(100, begin))}, row.chains(event)...)
			settling, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			settled := sync.OnceFunc(func() { close(release) })
			t.Cleanup(settled)
			go func() {
				defer close(done)
				sendChains(context.Background(), rig.deps, nil, uuid.Nil, sender, chains, func(owners []string) {
					if slices.Contains(owners, "T-2") {
						close(settling)
						<-release
					}
				})
			}()
			for range len(row.answers) + 1 {
				testwait.Receive(t, "each send to be made", sender.sent)
			}
			sender.acknowledge(t, slowTopic)
			testwait.Receive(t, "the outbox to settle the other owner", settling)
			for _, answer := range row.answers {
				fake.Set(begin.Add(answer.after))
				sender.acknowledge(t, answer.subject)
			}
			for _, c := range chains[1:] {
				for _, send := range c.sends {
					testwait.Until(t, "an answer that the outbox has not read", func() (int, bool) { return len(send.answer), len(send.answer) == 1 })
				}
			}
			fake.Advance(20 * time.Second)
			settled()
			testwait.Receive(t, "the chains to finish", done)
			fake.Advance(30 * time.Second)
			rig.deps.observePublished([]*batchEvent{event}, closedEvents{ids: []int64{1}}, sender)
			sum, count := metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`), metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`)
			if count != 1 || sum != row.want {
				t.Errorf("%v deliveries of %v s in all are observed, want one of %v s", count, sum, row.want)
			}
		})
	}
}

func TestAnIntentsSendIsTimedToItsListenersAnswer(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name      string
		delivered bool
		published bool
		want      float64
	}{
		{"the listener took the send", true, false, 3},
		{"nothing was delivered", false, false, 0},
		{"nothing was delivered beside a publish that the bus acknowledged", false, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			event := eventCreated(1, begin.Add(-time.Hour))
			delivery.Heard(commitNotice(begin, event))
			intent := model.DeliveryIntent{ID: "intent", EventID: new(int64(1)), EventCreatedAt: &event.event.CreatedAt}
			rig.deps.Intents = func(ctx context.Context, _ model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
				if err := turn.Await(ctx); err != nil {
					return model.IntentOutcome{}, err
				}
				fake.Advance(3 * time.Second)
				if row.delivered {
					fence.Delivered(sendSession)
				}
				fake.Advance(20 * time.Second)
				return model.IntentOutcome{Settled: true, State: model.IntentSent, Unsent: !row.delivered}, nil
			}
			sender := newTimedSender(fake)
			testwait.Receive(t, "the intent's relay to settle", runChains(rig.deps, sender, []*chain{
				timedChain("T-1", destination{subject: intentSubject(intent.ID), intent: &intent}, event),
			}))
			if row.published {
				event.sends = append(event.sends, &chainSend{
					event: event, dest: destination{subject: contracts.DispatchIssueSubject("TT", "T-1", "message.created")}, state: reached, busAnswer: sender.PublishAsync(event.item),
				})
				sender.acknowledge(t, event.item.Topic)
			}
			rig.deps.observePublished([]*batchEvent{event}, closedEvents{ids: []int64{1}}, sender)
			untimed := 0.0
			if row.want == 0 {
				untimed = 1
			}
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != untimed {
				t.Errorf("%v events are counted as untimed, want %v", got, untimed)
			}
			sum, count := metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`), metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`)
			if count != 1-untimed || sum != row.want {
				t.Errorf("%v deliveries of %v s in all are observed, want %v of %v s", count, sum, 1-untimed, row.want)
			}
		})
	}
}
