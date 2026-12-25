package outbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testnatsstream"
)

func metricValue(t testing.TB, registry *metrics.Registry, series string) float64 {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		name, value, found := strings.Cut(line, " ")
		if !found || name != series {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("the sample %q: %v", line, err)
		}
		return parsed
	}
	return 0
}

func sendSeries(t testing.TB, registry *metrics.Registry, destination, le string) (count, sum, under float64) {
	t.Helper()
	label := `destination="` + destination + `"`
	return metricValue(t, registry, SendTimeMetric+"_count{"+label+"}"),
		metricValue(t, registry, SendTimeMetric+"_sum{"+label+"}"),
		metricValue(t, registry, SendTimeMetric+`_bucket{`+label+`,le="`+le+`"}`)
}

func publishedCounter() (*metrics.Registry, *metrics.Counter) {
	registry := metrics.New()
	return registry, registry.NewCounter(EventsPublishedMetric, "the events the outbox published")
}

func publishedTotal(t *testing.T, registry *metrics.Registry) float64 {
	t.Helper()
	return metricValue(t, registry, EventsPublishedMetric)
}

type timedRig struct {
	clock    clock.Clock
	registry *metrics.Registry
	broker   *events.Broker
	deps     Deps
}

func newTimedRig(c clock.Clock) timedRig {
	registry := metrics.New()
	broker := events.NewBroker()
	broker.TimeDelivery(events.NewLiveDelivery(registry, c))
	deps := Deps{Broker: broker, SendTimes: NewSendTimes(registry), clock: c.Now}
	return timedRig{clock: c, registry: registry, broker: broker, deps: deps}
}

func (r timedRig) committed(id int64, at time.Time) *batchEvent {
	r.broker.Delivery().Heard("", fmt.Sprintf("%d:%d", at.UnixMicro(), id))
	return &batchEvent{pendingEvent: pendingEvent{event: model.Event{ID: id}},
		item: contracts.Envelope{EventID: fmt.Sprintf("dispatch-%d", id), SourceEventID: strconv.FormatInt(id, 10), DedupeKey: fmt.Sprintf("dispatch-%d", id)}}
}

type heldTimedSender struct {
	mu      sync.Mutex
	pending map[string]chan bus.Answer
	refuse  map[string]bool
	sent    chan string
	now     func() time.Time
}

func newHeldTimedSender(now func() time.Time) *heldTimedSender {
	return &heldTimedSender{pending: map[string]chan bus.Answer{}, refuse: map[string]bool{}, sent: make(chan string, 16), now: now}
}

func (s *heldTimedSender) take(subject string) <-chan bus.Answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := make(chan bus.Answer, 1)
	if s.refuse[subject] {
		delete(s.refuse, subject)
		answer <- bus.Answer{Err: fmt.Errorf("%w: too large", bus.ErrRefused), At: s.now()}
		return answer
	}
	s.pending[subject] = answer
	s.sent <- subject
	return answer
}

func (s *heldTimedSender) answer(t testing.TB, subject string, at time.Time) {
	t.Helper()
	s.mu.Lock()
	answer, ok := s.pending[subject]
	delete(s.pending, subject)
	s.mu.Unlock()
	if !ok {
		t.Fatalf("no send to %s is held", subject)
	}
	answer <- bus.Answer{At: at}
}

func (s *heldTimedSender) PublishAsyncAt(item contracts.Envelope) <-chan bus.Answer {
	return s.take(item.Topic)
}

func (s *heldTimedSender) PublishStoredAsyncAt(subject string, _ contracts.Envelope, _ string) <-chan bus.Answer {
	return s.take(subject)
}

func (s *heldTimedSender) RequestAt(subject string, _ contracts.Envelope, _ bus.RequestOptions) <-chan bus.Answer {
	return s.take(subject)
}

func (s *heldTimedSender) PublishAsync(contracts.Envelope) <-chan error {
	panic("the outbox took a timed sender's plain answer")
}

func (s *heldTimedSender) PublishStoredAsync(string, contracts.Envelope, string) <-chan error {
	panic("the outbox took a timed sender's plain answer")
}

func (s *heldTimedSender) Request(string, contracts.Envelope, bus.RequestOptions) <-chan error {
	panic("the outbox took a timed sender's plain answer")
}

func (s *heldTimedSender) Probe(time.Duration) error { return nil }

func runChains(deps Deps, sender bus.Sender, chains []*chain) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		sendChains(context.Background(), deps, nil, uuid.Nil, sender, chains, func(string) {})
	}()
	return done
}

func oneSend(event *batchEvent, dest destination) *chain {
	return &chain{owner: "owner", sends: []*chainSend{{event: event, dest: dest}}}
}

// Each send that reaches a destination is observed once, under its destination's kind: the owner's
// topic family, each session's agent subject - one whose first send NATS refused is observed once,
// when its stand-in reaches it - and a role's forward to its holder. A send that fails is not.
func TestOutboxCountsEachReachedDestinationByKind(t *testing.T) {
	t.Parallel()
	rig := newTimedRig(clocktest.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)))
	event := rig.committed(1, rig.clock.Now())
	const topic, first, second, failing = "notifications.dispatch.issue.T-1.message.created", "notifications.agent.s1", "notifications.agent.s2", "notifications.agent.s3"
	holder := contracts.LegacyAgentSubject(roleHolder)
	sender := newHeldTimedSender(rig.clock.Now)
	sender.refuse[second] = true
	done := runChains(rig.deps, sender, []*chain{
		oneSend(event, destination{subject: topic}),
		oneSend(event, destination{subject: first}),
		oneSend(event, destination{subject: second}),
		oneSend(event, destination{subject: failing}),
		oneSend(event, destination{subject: roleTopic, role: "reviewer", forward: &roleForward{holder: roleHolder, resolvedAt: rig.clock.Now()}}),
	})
	for range 5 {
		testwait.Receive(t, "each send to be made", sender.sent)
	}
	at := rig.clock.Now().Add(time.Second)
	for _, subject := range []string{topic, first, second, holder} {
		sender.answer(t, subject, at)
	}
	sender.mu.Lock()
	sender.pending[failing] <- bus.Answer{Err: fmt.Errorf("%w: no", bus.ErrNotAcknowledged), At: at}
	sender.mu.Unlock()
	testwait.Receive(t, "the chains to finish", done)
	for _, want := range []struct {
		destination string
		count       float64
	}{{sendOwnerTopic, 1}, {sendSession, 2}, {sendRoleForward, 1}, {sendRoleKept, 0}} {
		if count, sum, _ := sendSeries(t, rig.registry, want.destination, "1"); count != want.count || sum != want.count {
			t.Errorf("destination %s observed %v sends summing %v s, want %v of 1 s each", want.destination, count, sum, want.count)
		}
	}
}

// A send's time is the moment its own answer came, as the bus stamps it, less its own event's
// commit: of two sends issued together, the second answered at once and the first held 5 s past
// it, each is observed from its own commit to its own answer, and the second does not carry the
// first's wait. The held send is a topic send in one row and a role's kept copy in the other,
// whose answer is the stream's store of the copy.
func TestOutboxSendTimeIsStampedWhenItsAnswerArrives(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const topic, prompt = "notifications.dispatch.issue.T-1.message.created", "notifications.dispatch.issue.T-2.message.created"
	for _, row := range []struct {
		name, subject, kind string
		dest                destination
	}{
		{"a topic send", topic, sendOwnerTopic, destination{subject: topic}},
		{"a role's kept copy", bus.KeptRoleSubject("reviewer"), sendRoleKept, destination{subject: roleTopic, role: "reviewer", forward: &roleForward{keptFor: "reviewer"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTimedRig(clocktest.New(begin))
			early := rig.committed(1, begin)
			late := rig.committed(2, begin.Add(2*time.Second))
			sender := newHeldTimedSender(rig.clock.Now)
			done := runChains(rig.deps, sender, []*chain{oneSend(early, row.dest), oneSend(late, destination{subject: prompt})})
			testwait.Receive(t, "the first send", sender.sent)
			testwait.Receive(t, "the second send", sender.sent)
			sender.answer(t, prompt, begin.Add(3*time.Second))
			sender.answer(t, row.subject, begin.Add(8*time.Second))
			testwait.Receive(t, "the chains to finish", done)
			wantCount, wantSum, wantUnder := 1.0, 1.0, 1.0
			if row.kind == sendOwnerTopic {
				wantCount, wantSum = 2, 9
			} else if count, sum, under := sendSeries(t, rig.registry, row.kind, "1"); count != 1 || sum != 8 || under != 0 {
				t.Fatalf("the held %s observed %v times summing %v s, %v at or under 1 s, want once at 8 s: its age and its 5 s hold", row.kind, count, sum, under)
			}
			if count, sum, under := sendSeries(t, rig.registry, sendOwnerTopic, "1"); count != wantCount || sum != wantSum || under != wantUnder {
				t.Fatalf("the topic sends observed %v times summing %v s, %v at or under 1 s, want %v summing %v with the prompt send's 1 s its own commit to its own answer",
					count, sum, under, wantCount, wantSum)
			}
		})
	}
	t.Run("a stored forward rejected by its application fence", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(begin)
		rig := newTimedRig(fake)
		event := rig.committed(1, begin)
		sender := newHeldTimedSender(fake.Now)
		forward := &roleForward{holder: roleHolder, resolvedAt: begin}
		answer := forward.forward(rig.deps, sender, event.item, event.event.ID)
		subject := testwait.Receive(t, "the holder's forward to be sent", sender.sent)
		fake.StepWall(roles.ForwardFenceAge + roleForwardAckTimeout + time.Minute)
		sender.answer(t, subject, begin.Add(2*time.Second))
		got := testwait.Receive(t, "the late forward's refusal", answer)
		if !errors.Is(got.Err, roles.ErrForwardStoredTooLate) {
			t.Fatalf("the forward answered %v, want the application fence refusal", got.Err)
		}
		if count, sum, _ := sendSeries(t, rig.registry, sendRoleForward, "1"); count != 1 || sum != 2 {
			t.Fatalf("the stored forward observed %v sends summing %v s, want one transport acknowledgement at 2 s", count, sum)
		}
	})
	for _, row := range []struct {
		name, subject, kind string
	}{
		{"a topic answer after canceled settlement", topic, sendOwnerTopic},
		{"a session answer after canceled settlement", "notifications.agent.s1", sendSession},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				fake := clocktest.New(begin)
				rig := newTimedRig(fake)
				event := rig.committed(1, begin)
				sender := newHeldTimedSender(fake.Now)
				c := oneSend(event, destination{subject: row.subject})
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan struct{})
				go func() {
					defer close(done)
					sendChains(ctx, rig.deps, nil, uuid.Nil, sender, []*chain{c}, func(string) {})
				}()
				testwait.Receive(t, "the ordinary send to start", sender.sent)
				cancel()
				testwait.Receive(t, "settlement to return before its transport answer", done)
				if send := c.sends[0]; send.state != lost || !errors.Is(send.err, context.Canceled) {
					t.Fatalf("the canceled send settled as %v with %v, want lost with context canceled", send.state, send.err)
				}
				if count, _, _ := sendSeries(t, rig.registry, row.kind, "1"); count != 0 {
					t.Fatalf("the unanswered send observed %v acknowledgements, want none", count)
				}
				fake.Advance(20 * time.Second)
				sender.answer(t, row.subject, begin.Add(2*time.Second))
				synctest.Wait()
				if count, sum, _ := sendSeries(t, rig.registry, row.kind, "1"); count != 1 || sum != 2 {
					t.Fatalf("the late answer observed %v sends summing %v s, want one at its 2 s transport acknowledgement", count, sum)
				}
				if send := c.sends[0]; send.state != lost || !errors.Is(send.err, context.Canceled) {
					t.Fatalf("the late answer changed canceled settlement to %v with %v", send.state, send.err)
				}
				retried := oneSend(event, destination{subject: row.subject})
				retryDone := runChains(rig.deps, sender, []*chain{retried})
				testwait.Receive(t, "the retry to start", sender.sent)
				sender.answer(t, row.subject, begin.Add(4*time.Second))
				testwait.Receive(t, "the retry to settle", retryDone)
				if retried.sends[0].state != reached {
					t.Fatalf("the acknowledged retry settled as %v, want reached", retried.sends[0].state)
				}
				if count, sum, _ := sendSeries(t, rig.registry, row.kind, "1"); count != 2 || sum != 6 {
					t.Fatalf("the two transport attempts observed %v sends summing %v s, want two at 2 s and 4 s", count, sum)
				}
				for _, other := range []string{sendOwnerTopic, sendSession, sendRoleForward, sendRoleKept} {
					if other != row.kind {
						if count, _, _ := sendSeries(t, rig.registry, other, "1"); count != 0 {
							t.Errorf("the %s answers also observed %v sends under %s", row.kind, count, other)
						}
					}
				}
			})
		})
	}
}

// A send is timed from its event's commit: one whose transaction was held open 10 s before its
// commit and sent at once after it is observed under 1 s, and one sent 10 s after its commit at
// 10 s.
func TestOutboxSendTimeRunsFromTheCommit(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const held, prompt = "notifications.dispatch.issue.T-1.message.created", "notifications.dispatch.issue.T-2.message.created"
	rig := newTimedRig(clocktest.New(begin))
	heldTransaction := rig.committed(3, begin.Add(10*time.Second))
	sentLate := rig.committed(4, begin)
	sender := newHeldTimedSender(rig.clock.Now)
	done := runChains(rig.deps, sender, []*chain{oneSend(heldTransaction, destination{subject: held}), oneSend(sentLate, destination{subject: prompt})})
	testwait.Receive(t, "the first send", sender.sent)
	testwait.Receive(t, "the second send", sender.sent)
	sender.answer(t, held, begin.Add(10*time.Second+500*time.Millisecond))
	sender.answer(t, prompt, begin.Add(10*time.Second))
	testwait.Receive(t, "the chains to finish", done)
	if count, sum, under := sendSeries(t, rig.registry, sendOwnerTopic, "1"); count != 2 || sum != 10.5 || under != 1 {
		t.Fatalf("observed %v sends summing %v s with %v at or under 1 s, want 0.5 s from the held transaction's commit and 10 s from the other's", count, sum, under)
	}
}

func TestIntentSendTimeUsesItsDestinationAckBeforeSettlement(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	for _, kind := range []string{sendSession, sendRoleForward, sendRoleKept} {
		for _, settleFails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/settlement fails %v", kind, settleFails), func(t *testing.T) {
				t.Parallel()
				fake := clocktest.New(begin)
				rig := newTimedRig(fake)
				event := rig.committed(1, begin)
				intent := model.DeliveryIntent{ID: "intent", EventID: new(int64(1))}
				sent, release := make(chan struct{}), make(chan struct{})
				releaseSend := sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseSend)
				var answered atomic.Int32
				rig.deps.afterIntentSend = func(model.DeliveryIntent) { answered.Add(1) }
				rig.deps.Intents = func(
					ctx context.Context, _ model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
				) (model.IntentOutcome, error) {
					if err := turn.Await(ctx); err != nil {
						return model.IntentOutcome{}, err
					}
					fake.Advance(10 * time.Second)
					fence.Delivered(kind, begin.Add(time.Second))
					fence.Answered()
					close(sent)
					<-release
					if settleFails {
						return model.IntentOutcome{}, fmt.Errorf("settlement failed after the destination acknowledged")
					}
					return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
				}
				done := runChains(rig.deps, nil, []*chain{oneSend(event, destination{
					subject: intentSubject(intent.ID), intent: &intent,
				})})
				testwait.Receive(t, "the destination acknowledgement", sent)
				count, sum, _ := sendSeries(t, rig.registry, kind, "1")
				fake.Advance(20 * time.Second)
				releaseSend()
				testwait.Receive(t, "the intent settlement", done)
				if count != 1 || sum != 1 {
					t.Fatalf("before settlement %s observed %v sends summing %v s, want once at its 1 s acknowledgement", kind, count, sum)
				}
				if count, sum, _ := sendSeries(t, rig.registry, kind, "1"); count != 1 || sum != 1 {
					t.Fatalf("after settlement %s observed %v sends summing %v s, want once at 1 s", kind, count, sum)
				}
				if answered.Load() != 1 {
					t.Fatalf("the listener-answer kill point ran %d times, want 1 independently of delivery timing", answered.Load())
				}
				for _, other := range []string{sendOwnerTopic, sendSession, sendRoleForward, sendRoleKept} {
					if other != kind {
						if count, _, _ := sendSeries(t, rig.registry, other, "1"); count != 0 {
							t.Errorf("the %s send also observed %v sends under %s", kind, count, other)
						}
					}
				}
			})
		}
	}
}

func TestIntentSettlementWithoutASendObservesNoDestination(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		outcome model.IntentOutcome
		err     error
	}{
		{name: "already sent", outcome: model.IntentOutcome{Settled: true, State: model.IntentSent}},
		{name: "held by another sender"},
		{name: "fenced", err: errIntentFenced},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTimedRig(clocktest.New(begin))
			event := rig.committed(1, begin)
			intent := model.DeliveryIntent{ID: "no-send", EventID: new(int64(1))}
			rig.deps.Intents = func(
				_ context.Context, _ model.DeliveryIntent, _ *model.SendTurn, _ model.Fence,
			) (model.IntentOutcome, error) {
				return row.outcome, row.err
			}
			testwait.Receive(t, "the no-send intent settlement", runChains(rig.deps, nil, []*chain{
				oneSend(event, destination{subject: intentSubject(intent.ID), intent: &intent}),
			}))
			for _, kind := range []string{sendOwnerTopic, sendSession, sendRoleForward, sendRoleKept} {
				if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
					t.Errorf("settlement without a send observed %v sends under %s", count, kind)
				}
			}
		})
	}
}

func TestIntentSendTimeRejectsUnknownDestinationKinds(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	rig := newTimedRig(clocktest.New(begin))
	rig.committed(1, begin)
	fence := intentFence(rig.deps, uuid.Nil, model.DeliveryIntent{EventID: new(int64(1))})
	fence.Delivered("notifications.agent.unbounded", begin.Add(time.Second))
	for _, kind := range []string{sendOwnerTopic, sendSession, sendRoleForward, sendRoleKept} {
		if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
			t.Errorf("an unknown destination kind observed %v sends under %s", count, kind)
		}
	}
}

func TestIntentWithoutEventIDObservesNoSend(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	for _, stamped := range []bool{false, true} {
		t.Run(fmt.Sprintf("event zero stamped %v", stamped), func(t *testing.T) {
			t.Parallel()
			rig := newTimedRig(clocktest.New(begin))
			if stamped {
				rig.committed(0, begin)
			}
			fence := intentFence(rig.deps, uuid.Nil, model.DeliveryIntent{ID: "adopted-no-event"})
			fence.Delivered(sendSession, begin.Add(time.Second))
			if waiting := rig.broker.Delivery().Waiting(); waiting != 0 {
				t.Fatalf("an intent with no event id queued %d unstamped deliveries, want 0", waiting)
			}
			for _, kind := range []string{sendOwnerTopic, sendSession, sendRoleForward, sendRoleKept} {
				if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
					t.Errorf("an intent with no event id observed %v sends under %s", count, kind)
				}
			}
		})
	}
}

func TestCancelledBatchWaitsForEveryIntentRelay(t *testing.T) {
	t.Parallel()
	for _, count := range []int{1, chainRelayWindow} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				started := make(chan struct{}, count)
				cancelled := make(chan struct{}, count)
				release := make(chan struct{})
				releaseRelays := sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseRelays)
				var active atomic.Int32
				deps := Deps{Intents: func(
					ctx context.Context, _ model.DeliveryIntent, _ *model.SendTurn, _ model.Fence,
				) (model.IntentOutcome, error) {
					active.Add(1)
					defer active.Add(-1)
					started <- struct{}{}
					<-ctx.Done()
					cancelled <- struct{}{}
					<-release
					return model.IntentOutcome{}, ctx.Err()
				}}
				c := &chain{owner: "owner"}
				for index := range count {
					c.sends = append(c.sends, &chainSend{dest: destination{
						intent: &model.DeliveryIntent{ID: strconv.Itoa(index)},
					}})
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					sendChains(ctx, deps, nil, uuid.Nil, nil, []*chain{c}, func(string) {})
				}()
				for range count {
					testwait.Receive(t, "each relay starting", started)
				}
				cancel()
				for range count {
					testwait.Receive(t, "each relay seeing cancellation", cancelled)
				}
				synctest.Wait()
				returned := false
				select {
				case <-done:
					returned = true
				default:
				}
				releaseRelays()
				testwait.Receive(t, "the cancelled batch draining every relay", done)
				if returned || active.Load() != 0 {
					t.Fatalf("the batch returned before relay completion: returned early %v, active relays %d", returned, active.Load())
				}
				for _, send := range c.sends {
					if send.answer != nil || send.launchedAhead {
						t.Errorf("the batch left an intent relay unread: %+v", send)
					}
				}
			})
		})
	}
}

func TestPostIntentCopiesThatSendNothingObserveNoDestination(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, attempt string
		want          sendState
	}{
		{name: "delivered mention", attempt: "sent", want: skipped},
		{name: "pending mention", attempt: "pending", want: waiting},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			const comment = "00000000-0000-0000-0009-000000000002"
			const session = "s-post-intent"
			const target = "session:" + session
			seedDelivery(t, database, comment, target, session, row.attempt)
			rig := newTimedRig(clocktest.New(fixtureTime))
			rig.deps.Store = database
			c := oneSend(rig.committed(1, fixtureTime), destination{
				subject: contracts.LegacyAgentSubject(session), postIntentComment: comment,
				postIntentTargets: []string{target},
			})
			testwait.Receive(t, "the post-intent copy decision", runChains(rig.deps, nil, []*chain{c}))
			if send := c.sends[0]; send.state != row.want || send.sent() {
				t.Fatalf("the copy was settled %v and counted sent %v, want %v and no send", send.state, send.sent(), row.want)
			}
			for _, kind := range []string{sendOwnerTopic, sendSession, sendRoleForward, sendRoleKept} {
				if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
					t.Errorf("a copy sent to nobody observed %v sends under %s", count, kind)
				}
			}
		})
	}
}

// A batch that publishes two events adds 2 to the count of events the outbox published, and one
// whose one event backs off, its send having failed, adds nothing.
func TestTheOutboxCountsEachEventItPublishes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	message := func(body string) model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body},
		})
	}
	first, second := message("first"), message("second")
	registry, counter := publishedCounter()
	publisher := &recordingPublisher{}
	outbox := holding(t, withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, EventsPublished: counter}))
	outbox.scan(ctx, unfenced{})
	if publishedAt(t, database, first.ID) == nil || publishedAt(t, database, second.ID) == nil {
		t.Fatal("the batch left an event unpublished")
	}
	if got := publishedTotal(t, registry); got != 2 {
		t.Fatalf("a batch that published two events counted %v, want 2", got)
	}
	publisher.setFailTopic("notifications.dispatch.issue.T-1.message.created")
	third := message("third")
	outbox.scan(ctx, unfenced{})
	if publishedAt(t, database, third.ID) != nil {
		t.Fatal("the event whose send failed was marked published")
	}
	if got := publishedTotal(t, registry); got != 2 {
		t.Fatalf("a batch whose one event backed off moved the count to %v, want it still 2", got)
	}
}

// A record that moves an event to published counts it, and a later record of the same event, by
// another process, counts nothing. Two records of one event that overlap - a third connection holds
// the event's row until both wait on it - count it once between them.
func TestARecordOfAnEventAlreadyClosedAddsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	message := func(body string) model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body},
		})
	}
	record := func(event model.Event, counter *metrics.Counter) error {
		_, err := recordBatch(ctx, Deps{Store: database, EventsPublished: counter}, []outcome{{id: event.ID, state: published}}, uuid.New(), graphWrite{})
		return err
	}
	closed := message("closed")
	firstRegistry, firstCounter := publishedCounter()
	secondRegistry, secondCounter := publishedCounter()
	if err := record(closed, firstCounter); err != nil {
		t.Fatalf("the first record: %v", err)
	}
	if err := record(closed, secondCounter); err != nil {
		t.Fatalf("the second record: %v", err)
	}
	if first, second := publishedTotal(t, firstRegistry), publishedTotal(t, secondRegistry); first != 1 || second != 0 {
		t.Fatalf("the first record counted %v and the later one %v, want 1 and 0", first, second)
	}

	overlapped := message("overlapped")
	locker, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the row's holder: %v", err)
	}
	defer locker.Rollback(ctx)
	if _, err := locker.Exec(ctx, `select 1 from events where id = $1 for update`, overlapped.ID); err != nil {
		t.Fatalf("lock the event's row: %v", err)
	}
	registries := make([]*metrics.Registry, 2)
	errs := make(chan error, 2)
	for index := range registries {
		var counter *metrics.Counter
		registries[index], counter = publishedCounter()
		go func() { errs <- record(overlapped, counter) }()
	}
	testwait.Until(t, "both records to wait on the event's row", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(ctx, database, "%")
		if err != nil {
			t.Fatalf("count the lock waits: %v", err)
		}
		return waiting, waiting >= 2
	})
	if err := locker.Commit(ctx); err != nil {
		t.Fatalf("release the event's row: %v", err)
	}
	for range registries {
		if err := testwait.Receive(t, "an overlapping record to return", errs); err != nil {
			t.Fatalf("an overlapping record: %v", err)
		}
	}
	if total := publishedTotal(t, registries[0]) + publishedTotal(t, registries[1]); total != 1 {
		t.Fatalf("the two overlapping records counted %v and %v, want 1 between them", publishedTotal(t, registries[0]), publishedTotal(t, registries[1]))
	}
}

type delayedTimedWindow struct {
	bus.Sender
	timed   bus.TimedSender
	delayed map[string]bool
	clock   *clocktest.Fake
	delay   time.Duration
}

func (w delayedTimedWindow) later(subject string, answer <-chan bus.Answer) <-chan bus.Answer {
	if !w.delayed[subject] {
		return answer
	}
	out := make(chan bus.Answer, 1)
	go func() {
		got := <-answer
		w.clock.Advance(w.delay)
		out <- got
	}()
	return out
}

func (w delayedTimedWindow) PublishAsyncAt(item contracts.Envelope) <-chan bus.Answer {
	return w.later(item.Topic, w.timed.PublishAsyncAt(item))
}

func (w delayedTimedWindow) PublishStoredAsyncAt(subject string, item contracts.Envelope, msgID string) <-chan bus.Answer {
	return w.later(subject, w.timed.PublishStoredAsyncAt(subject, item, msgID))
}

func (w delayedTimedWindow) RequestAt(subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan bus.Answer {
	return w.later(subject, w.timed.RequestAt(subject, item, opts))
}

type delayedPlainWindow struct {
	bus.Sender
	delayed map[string]bool
	clock   *clocktest.Fake
	delay   time.Duration
}

func (w delayedPlainWindow) later(subject string, answer <-chan error) <-chan error {
	if !w.delayed[subject] {
		return answer
	}
	out := make(chan error, 1)
	go func() {
		err := <-answer
		w.clock.Advance(w.delay)
		out <- err
	}()
	return out
}

func (w delayedPlainWindow) PublishAsync(item contracts.Envelope) <-chan error {
	return w.later(item.Topic, w.Sender.PublishAsync(item))
}

func (w delayedPlainWindow) Request(subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan error {
	return w.later(subject, w.Sender.Request(subject, item, opts))
}

// On a real NATS, a send whose acknowledgement the outbox reads 2 s after it came, on the clock it
// stamps answers on, is observed from its commit to the acknowledgement, under 1 s, not to the
// read: a topic send and a role forward to its holder alike. With the wrapper's timed sends taken
// away, the outbox stamps the plain answer as it reads it and the same send is observed at 2 s or
// more, which shows the time is the bus's.
func TestADelayedReadOfAnAcknowledgementDoesNotEnterTheSendTime(t *testing.T) {
	t.Parallel()
	const delay = 2 * time.Second
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	const holder = "ses_delayed_read_holder"
	agent := contracts.LegacyAgentSubject(holder)
	for _, row := range []struct {
		name, subject, destination string
		dest                       func(event int64) destination
	}{
		{"a topic send", "notifications.dispatch.issue.T-1.message.created", sendOwnerTopic, func(int64) destination {
			return destination{subject: "notifications.dispatch.issue.T-1.message.created"}
		}},
		{"a role forward", agent, sendRoleForward, func(int64) destination {
			return destination{subject: roleTopic, role: "reviewer", forward: &roleForward{holder: holder, resolvedAt: time.Now()}}
		}},
	} {
		for _, timed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, timed %v", row.name, timed), func(t *testing.T) {
				fake := clocktest.New(time.Now())
				rig := newTimedRig(fake)
				id := time.Now().UnixNano()
				event := rig.committed(id, rig.broker.Now())
				window := client.WindowUntil(nil)
				delayed := map[string]bool{row.subject: true}
				var sender bus.Sender = delayedPlainWindow{Sender: window, delayed: delayed, clock: fake, delay: delay}
				if timed {
					sender = delayedTimedWindow{Sender: window, timed: window.(bus.TimedSender), delayed: delayed, clock: fake, delay: delay}
				}
				testwait.Receive(t, "the send's chain to finish", runChains(rig.deps, sender, []*chain{oneSend(event, row.dest(id))}))
				count, sum, _ := sendSeries(t, rig.registry, row.destination, "1")
				switch {
				case count != 1:
					t.Fatalf("observed %v sends, want 1", count)
				case timed && sum >= 1:
					t.Fatalf("the send read %s late was observed at %v s, want under 1 s: the read's delay entered it", delay, sum)
				case !timed && sum < delay.Seconds():
					t.Fatalf("the plain answer stamped at its read was observed at %v s, want at least %s", sum, delay)
				}
			})
		}
	}
}

type timedHeldPublisher struct {
	*heldPublisher
	now func() time.Time
}

func (p timedHeldPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return timedHeldWindow{Sender: p.heldPublisher.WindowUntil(deadline), now: p.now}
}

type timedHeldWindow struct {
	bus.Sender
	now func() time.Time
}

func (w timedHeldWindow) stamped(plain <-chan error) <-chan bus.Answer {
	answer := make(chan bus.Answer, 1)
	go func() {
		err := <-plain
		answer <- bus.Answer{Err: err, At: w.now()}
	}()
	return answer
}

func (w timedHeldWindow) PublishAsyncAt(item contracts.Envelope) <-chan bus.Answer {
	return w.stamped(w.PublishAsync(item))
}

func (w timedHeldWindow) PublishStoredAsyncAt(subject string, item contracts.Envelope, msgID string) <-chan bus.Answer {
	return w.stamped(w.PublishStoredAsync(subject, item, msgID))
}

func (w timedHeldWindow) RequestAt(subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan bus.Answer {
	return w.stamped(w.Request(subject, item, opts))
}

// The publisher keeps its hold and its oldest-unsent gauge while its sends to NATS are held, so a
// stalled delivery shows twice: the gauge served on /metrics rises past 10 while the send waits,
// and once the send goes through it is observed at more than 10 s from its event's commit, to the
// moment its timed answer carries, the moment the test let it go on the broker's clock.
func TestOutboxSendTimeShowsAStalledDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var began time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	fake := clocktest.New(began)
	registry := metrics.New()
	broker := events.NewBroker()
	broker.TimeDelivery(events.NewLiveDelivery(registry, fake))
	publisher := timedHeldPublisher{heldPublisher: &heldPublisher{}, now: fake.Now}
	outbox := New(withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener,
		Metrics: registry, SendTimes: NewSendTimes(registry)}))
	outbox.unsent.clock = fake
	stop := runOn(t, outbox)
	defer stop()
	waitFor(t, "the outbox taking the publisher hold", outbox.Publishing)
	tick := began.Add(oldestUnsentReadEvery)
	fake.AwaitArmedAt(t, "the gauge's tick after its read at the hold's start", tick)

	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "stalled"},
	})
	broker.Publish(event)
	waitFor(t, "the event's sends made and held unanswered", func() bool { return len(publisher.sent()) > 0 })
	committedAt := broker.Now()
	gauge := float64(0)
	for {
		fake.Set(tick)
		fake.AwaitArmedAt(t, "the gauge's tick after its read at "+tick.Format(time.RFC3339Nano), tick.Add(oldestUnsentReadEvery))
		gauge = metricValue(t, registry, OldestUnsentMetric)
		if tick.Sub(committedAt) >= 10*time.Second && gauge >= 11 {
			break
		}
		if tick.Sub(committedAt) > 35*time.Second {
			t.Fatalf("the send held %s: /metrics serves %s at %v, want it at 11 or more while the send waits", tick.Sub(committedAt), OldestUnsentMetric, gauge)
		}
		tick = tick.Add(oldestUnsentReadEvery)
	}
	answered := 0
	waitFor(t, "the event marked published once its sends were answered", func() bool {
		sent := len(publisher.sent())
		publisher.accept(answered, sent)
		answered = sent
		return publishedAt(t, database, event.ID) != nil
	})
	count, _, under := sendSeries(t, registry, sendOwnerTopic, "10")
	if count == 0 || under != 0 {
		t.Fatalf("the stalled sends were observed %v times, %v of them at or under 10 s, want every one past 10 s (the gauge read %v)", count, under, gauge)
	}
}

// A mention's fallback copy, which the fallback pass sends long after the scan held it back, is
// observed once under session from its event's commit to its own answer: the pass's send, 4 s
// after the commit on the broker's clock, is observed at 4 s.
func TestAFallbackCopyIsTimedFromItsEventsCommit(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	deliveries := clocktest.New(begin)
	rig := newTimedRig(deliveries)
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: rig.broker, SendTimes: rig.deps.SendTimes}
	commentID := seedHeldFallbackCopy(ctx, t, deps)
	var eventID int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from events where type = 'comment.created'`).Scan(&eventID); err != nil {
		t.Fatalf("read the comment's event: %v", err)
	}
	beforeCount, beforeSum, _ := sendSeries(t, rig.registry, sendSession, "1")
	deliveries.Advance(4 * time.Second)
	bareOutbox(deps, holdingProcess(t, database)).publishFallbackCopies(ctx, unfenced{})
	if row := readHeldCopy(t, database, commentID, "notifications.agent.s1"); !row.published {
		t.Fatalf("the fallback pass left s1's copy unpublished: %+v", row)
	}
	count, sum, _ := sendSeries(t, rig.registry, sendSession, "1")
	if count-beforeCount != 1 || sum-beforeSum != 4 {
		t.Fatalf("the fallback copy was observed %v times summing %v s under session, want once at 4 s from its event's commit", count-beforeCount, sum-beforeSum)
	}
}

// A copy whose hour on a role's kept lane ended is kept again by the expiry pass, an hour or more
// after its event committed, and that keep is observed under role_kept: from the commit, its
// whole age, while the timer of live deliveries still keeps the event's stamp; and as a delivery
// whose stamp never came (unstampedSeconds, past the last bound) once a later stamp, arriving more
// than an hour after it (stampKeep), has evicted it - not as a short time either way.
func TestAnExpiredKeptCopysKeepIsTimedFromItsCommit(t *testing.T) {
	t.Parallel()
	for _, evicted := range []bool{false, true} {
		t.Run(fmt.Sprintf("its stamp evicted %v", evicted), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			role := fmt.Sprintf("expiry-timed-%v", evicted)
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			now := time.Now().Truncate(time.Microsecond)
			deliveries := clocktest.New(now)
			registry := metrics.New()
			rig.broker.TimeDelivery(events.NewLiveDelivery(registry, deliveries))
			committed := now.Add(-61 * time.Minute)
			rig.broker.Delivery().Heard("", fmt.Sprintf("%d:%d", committed.UnixMicro(), event.ID))
			deps := rig.deps()
			deps.SendTimes = NewSendTimes(registry)
			outbox := holding(t, deps)
			outbox.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies after the scan, want 1", role, len(lane))
			}
			beforeCount, beforeSum, beforeUnder := sendSeries(t, registry, sendRoleKept, "60")
			if evicted {
				deliveries.Advance(61 * time.Minute)
				rig.broker.Delivery().Heard("", fmt.Sprintf("%d:%d", deliveries.Now().UnixMicro(), event.ID+1000))
			}
			expire(t, rig.client, role, lane[0])
			outbox.passKeptExpiries(ctx, unfenced{})
			if lane := keptLane(t, rig.client, role); len(lane) != 2 {
				t.Fatalf("role %s's kept lane holds %d copies after the expiry pass, want the copy kept again", role, len(lane))
			}
			if evicted {
				deliveries.Advance(events.StampWait)
			}
			var count, sum, under float64
			testwait.Until(t, "the keep again to be observed", func() (float64, bool) {
				count, sum, under = sendSeries(t, registry, sendRoleKept, "60")
				return count, count-beforeCount == 1
			})
			took, inTop := sum-beforeSum, under == beforeUnder
			age := time.Since(committed).Seconds()
			switch {
			case !inTop:
				t.Fatalf("the keep again was observed at %v s within the last bound, want past it: an hour or more from its commit", took)
			case !evicted && (took < 61*60 || took > age):
				t.Fatalf("the keep again was observed at %v s, want its age from the commit, between %v and %v s", took, 61*60, age)
			case evicted && (took < events.StampWait.Seconds()-0.001 || took > events.StampWait.Seconds()+1):
				t.Fatalf("the keep again of an event whose stamp was evicted was observed at %v s, want the timer's unstamped value, just past %v s", took, events.StampWait.Seconds())
			}
		})
	}
}

type delayedHandover struct {
	Publisher
	timed   bool
	holder  string
	clock   *clocktest.Fake
	claim   func()
	claimed atomic.Bool
}

func (p *delayedHandover) WindowUntil(deadline func() time.Time) bus.Sender {
	window := p.Publisher.WindowUntil(deadline)
	delayed := map[string]bool{contracts.LegacyAgentSubject(p.holder): true}
	if p.timed {
		return handoverTimedWindow{delayedTimedWindow{Sender: window, timed: window.(bus.TimedSender), delayed: delayed, clock: p.clock, delay: 2 * time.Second}, p}
	}
	return handoverPlainWindow{delayedPlainWindow{Sender: window, delayed: delayed, clock: p.clock, delay: 2 * time.Second}, p}
}

func (p *delayedHandover) claimOnce() {
	if p.claimed.CompareAndSwap(false, true) {
		p.claim()
	}
}

type handoverTimedWindow struct {
	delayedTimedWindow
	handover *delayedHandover
}

func (w handoverTimedWindow) PublishStoredAsyncAt(subject string, item contracts.Envelope, msgID string) <-chan bus.Answer {
	w.handover.claimOnce()
	return w.delayedTimedWindow.PublishStoredAsyncAt(subject, item, msgID)
}

type handoverPlainWindow struct {
	delayedPlainWindow
	handover *delayedHandover
}

func (w handoverPlainWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	w.handover.claimOnce()
	return w.delayedPlainWindow.PublishStoredAsync(subject, item, msgID)
}

// A kept copy handed over to the holder that claimed its role under the keep, whose forward's
// acknowledgement the outbox reads 2 s after it came on the broker's clock - the keep's answer
// passed at once, since the handover starts only once the keep is answered - is observed under
// role_forward from its commit to that acknowledgement, under 1 s. Without the window's timed sends
// the outbox stamps the plain answer as it reads it, and the same handover is observed at 2 s or
// more.
func TestADelayedReadOfAHandoversAcknowledgementDoesNotEnterItsSendTime(t *testing.T) {
	t.Parallel()
	for _, timed := range []bool{true, false} {
		t.Run(fmt.Sprintf("timed %v", timed), func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			role, holder := fmt.Sprintf("handover-timed-%v", timed), fmt.Sprintf("ses_handover_timed_%v", timed)
			rig.silent(t, contracts.RoleTopicPrefix+role)
			recv := rig.receiver(t, holder)
			kept := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			registry := metrics.New()
			fake := clocktest.New(time.Now())
			rig.broker.TimeDelivery(events.NewLiveDelivery(registry, fake))
			rig.broker.Delivery().Heard("", fmt.Sprintf("%d:%d", rig.broker.Now().UnixMicro(), kept.ID))
			publisher := &delayedHandover{Publisher: rig.client, timed: timed, holder: holder, clock: fake, claim: func() {
				if err := rig.claimUnder(role, holder, session.SessionEntry{SelfSubscribed: true}); err != nil {
					t.Errorf("claim role %s under the keep: %v", role, err)
				}
			}}
			deps := rig.publisherOn(publisher)
			deps.clock = roleRigNow
			deps.SendTimes = NewSendTimes(registry)
			holding(t, deps).scan(context.Background(), unfenced{})
			handedNow(t, recv, "the copy kept for a role claimed under the keep")
			count, sum, _ := sendSeries(t, registry, sendRoleForward, "1")
			switch {
			case count != 1:
				t.Fatalf("observed %v handovers, want 1", count)
			case timed && sum >= 1:
				t.Fatalf("the handover read 2 s late was observed at %v s, want under 1 s: the read's delay entered it", sum)
			case !timed && sum < 2:
				t.Fatalf("the handover's plain answer stamped at its read was observed at %v s, want at least 2 s", sum)
			}
		})
	}
}
