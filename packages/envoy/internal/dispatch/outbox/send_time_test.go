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
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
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
	deps := Deps{Broker: broker, SendTimes: NewSendTimes(registry), clock: c.Now}
	return timedRig{clock: c, registry: registry, broker: broker, deps: deps}
}

func eventCreated(id int64, at time.Time) *batchEvent {
	key := fmt.Sprintf("dispatch-%d", id)
	return &batchEvent{pendingEvent: pendingEvent{event: model.Event{ID: id, CreatedAt: at}},
		item: contracts.Envelope{EventID: key, SourceEventID: strconv.FormatInt(id, 10), DedupeKey: key, IssuedAt: at.UnixMilli()}}
}

type heldSender struct {
	mu      sync.Mutex
	pending map[string]chan error
	refuse  map[string]bool
	sent    chan string
}

func newHeldSender() *heldSender {
	return &heldSender{pending: map[string]chan error{}, refuse: map[string]bool{}, sent: make(chan string, 16)}
}

func (s *heldSender) take(subject string) <-chan error {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := make(chan error, 1)
	if s.refuse[subject] {
		delete(s.refuse, subject)
		answer <- fmt.Errorf("%w: too large", bus.ErrRefused)
		return answer
	}
	s.pending[subject] = answer
	s.sent <- subject
	return answer
}

func (s *heldSender) answer(t testing.TB, subject string, err error) {
	t.Helper()
	s.mu.Lock()
	answer, ok := s.pending[subject]
	delete(s.pending, subject)
	s.mu.Unlock()
	if !ok {
		t.Fatalf("no send to %s is held", subject)
	}
	answer <- err
}

func (s *heldSender) PublishAsync(item contracts.Envelope) <-chan error { return s.take(item.Topic) }

func (s *heldSender) PublishStoredAsync(subject string, _ contracts.Envelope, _ string) <-chan error {
	return s.take(subject)
}

func (s *heldSender) Request(subject string, _ contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return s.take(subject)
}

func (s *heldSender) Probe(time.Duration) error { return nil }

func awaitObserved(t testing.TB, rig timedRig, destination string, want float64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%v sends observed under %s", want, destination), func() bool {
		count, _, _ := sendSeries(t, rig.registry, destination, "1")
		return count == want
	})
}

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
	fake := clocktest.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC))
	rig := newTimedRig(fake)
	event := eventCreated(1, rig.clock.Now())
	const topic, first, second, failing = "notifications.dispatch.issue.T-1.message.created", "notifications.agent.s1", "notifications.agent.s2", "notifications.agent.s3"
	holder := contracts.LegacyAgentSubject(roleHolder)
	sender := newHeldSender()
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
	fake.Advance(time.Second)
	for _, subject := range []string{topic, first, second, holder} {
		sender.answer(t, subject, nil)
	}
	sender.answer(t, failing, fmt.Errorf("%w: no", bus.ErrNotAcknowledged))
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

// A send's time is the moment the outbox reads its answer, less its own event's created_at: of two
// sends issued together, the second answered at once and the first held 5 s past it, each is
// observed from its own event to its own answer, and the second does not carry the first's wait.
// The held send is a topic send in one row and a role's kept copy in the other, whose answer is
// the stream's store of the copy. A forward the stream stored too late for its fence did reach the
// stream, so it is observed though the outbox sends the event again.
func TestOutboxSendTimeIsTakenWhenItsAnswerIsRead(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const topic, prompt = "notifications.dispatch.issue.T-1.message.created", "notifications.dispatch.issue.T-2.message.created"
	for _, row := range []struct {
		name, subject, kind string
		dest                destination
		count, sum          float64
	}{
		{"a topic send", topic, sendOwnerTopic, destination{subject: topic}, 2, 9},
		{"a role's kept copy", bus.KeptRoleSubject("reviewer"), sendRoleKept, destination{subject: roleTopic, role: "reviewer", forward: &roleForward{keptFor: "reviewer"}}, 1, 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			early, late := eventCreated(1, begin), eventCreated(2, begin.Add(2*time.Second))
			sender := newHeldSender()
			done := runChains(rig.deps, sender, []*chain{oneSend(early, row.dest), oneSend(late, destination{subject: prompt})})
			testwait.Receive(t, "the first send", sender.sent)
			testwait.Receive(t, "the second send", sender.sent)
			fake.Set(begin.Add(3 * time.Second))
			sender.answer(t, prompt, nil)
			awaitObserved(t, rig, sendOwnerTopic, 1)
			if _, sum, _ := sendSeries(t, rig.registry, sendOwnerTopic, "1"); sum != 1 {
				t.Fatalf("the prompt send was observed at %v s, want 1 s, its own event to its own answer", sum)
			}
			fake.Set(begin.Add(8 * time.Second))
			sender.answer(t, row.subject, nil)
			testwait.Receive(t, "the chains to finish", done)
			if count, sum, _ := sendSeries(t, rig.registry, row.kind, "1"); count != row.count || sum != row.sum {
				t.Fatalf("%s is observed %v times summing %v s, want %v summing %v with the held send at 8 s", row.kind, count, sum, row.count, row.sum)
			}
		})
	}
	t.Run("a stored forward rejected by its application fence", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(begin)
		rig := newTimedRig(fake)
		event := eventCreated(1, begin)
		sender := newHeldSender()
		forward := &roleForward{holder: roleHolder, resolvedAt: begin}
		answer := forward.forward(rig.deps, sender, event.item)
		subject := testwait.Receive(t, "the holder's forward to be sent", sender.sent)
		fake.StepWall(roles.ForwardFenceAge + roleForwardAckTimeout + time.Minute)
		sender.answer(t, subject, nil)
		if err := testwait.Receive(t, "the late forward's refusal", answer); !errors.Is(err, roles.ErrForwardStoredTooLate) {
			t.Fatalf("the forward answered %v, want the application fence refusal", err)
		}
		if count, _, _ := sendSeries(t, rig.registry, sendRoleForward, "1"); count != 1 {
			t.Fatalf("the stored forward observed %v sends, want one", count)
		}
	})
	for outcome, kind := range map[rolesend.Outcome]string{
		rolesend.Delivered: sendRoleForward, rolesend.Stored: sendRoleKept, rolesend.Unavailable: "", rolesend.Refused: "",
	} {
		t.Run("a copy that the role service answers "+string(outcome), func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			rig.deps.RoleSender = sendsRoles(func(rolesend.Request) rolesend.Answer {
				fake.Set(begin.Add(8 * time.Second))
				return rolesend.Answer{Outcome: outcome}
			})
			forward := &roleForward{holder: roleHolder, resolvedAt: begin, service: &serviceSend{role: "reviewer"}}
			testwait.Receive(t, "the role service's answer", forward.send(t.Context(), rig.deps, nil, eventCreated(1, begin).item, nil))
			for _, series := range []string{sendOwnerTopic, sendSession, sendRoleForward, sendRoleKept} {
				want := 0.0
				if series == kind {
					want = 1
				}
				if count, sum, _ := sendSeries(t, rig.registry, series, "1"); count != want || sum != want*8 {
					t.Errorf("%s is observed %v times summing %v s, want %v at 8 s", series, count, sum, want)
				}
			}
		})
	}
}

type sendsRoles func(rolesend.Request) rolesend.Answer

func (f sendsRoles) Send(_ context.Context, request rolesend.Request) rolesend.Answer {
	return f(request)
}

// A send is timed from its event's created_at on the database's clock to the outbox's own clock, and
// a process whose clock is behind the database's observes 0, never a time below it.
func TestOutboxSendTimeIsNeverBelowZero(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const topic = "notifications.dispatch.issue.T-1.message.created"
	for _, row := range []struct {
		name    string
		created time.Time
		sum     float64
	}{
		{"an event created 10 s before", begin.Add(-10 * time.Second), 10},
		{"an event whose created_at is ahead of the outbox's clock", begin.Add(2 * time.Second), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTimedRig(clocktest.New(begin))
			sender := newHeldSender()
			done := runChains(rig.deps, sender, []*chain{oneSend(eventCreated(1, row.created), destination{subject: topic})})
			testwait.Receive(t, "the send", sender.sent)
			sender.answer(t, topic, nil)
			testwait.Receive(t, "the chain to finish", done)
			if count, sum, _ := sendSeries(t, rig.registry, sendOwnerTopic, "1"); count != 1 || sum != row.sum {
				t.Fatalf("observed %v sends summing %v s, want one of %v s", count, sum, row.sum)
			}
		})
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
				event := eventCreated(1, begin)
				intent := model.DeliveryIntent{ID: "intent", EventID: new(int64(1)), EventCreatedAt: &begin}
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
					fake.Advance(time.Second)
					fence.Delivered(kind)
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
			event := eventCreated(1, begin)
			intent := model.DeliveryIntent{ID: "no-send", EventID: new(int64(1)), EventCreatedAt: &begin}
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
	fence := intentFence(rig.deps, uuid.Nil, model.DeliveryIntent{EventID: new(int64(1)), EventCreatedAt: &begin})
	fence.Delivered("notifications.agent.unbounded")
	for _, kind := range []string{sendOwnerTopic, sendSession, sendRoleForward, sendRoleKept} {
		if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
			t.Errorf("an unknown destination kind observed %v sends under %s", count, kind)
		}
	}
}

func TestIntentWithNoEventObservesNoSend(t *testing.T) {
	t.Parallel()
	rig := newTimedRig(clocktest.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)))
	fence := intentFence(rig.deps, uuid.Nil, model.DeliveryIntent{ID: "adopted-no-event"})
	fence.Delivered(sendSession)
	for _, kind := range []string{sendOwnerTopic, sendSession, sendRoleForward, sendRoleKept} {
		if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
			t.Errorf("an intent with no event observed %v sends under %s", count, kind)
		}
	}
}

// An intent can be written long after its event: an adoption writes one for an attempt an older
// build left. Both reads of an intent, the event's batch and the intent pass, give the event's
// created_at beside the intent's own, and the send is timed from the event's.
func TestAnIntentNewerThanItsEventIsTimedFromTheEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "left by an older build"},
	})
	var created time.Time
	if err := database.Pool.QueryRow(ctx, `
		update events set created_at = now() - interval '1 hour', published_at = now() where id = $1 returning created_at
	`, event.ID).Scan(&created); err != nil {
		t.Fatalf("age the event: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, connected_only, dedupe_id, state)
		values ('message', gen_random_uuid(), 'session:s1', 1, $1, 'T-1', $2, 's1', 'direct', 'steer', false, 'newer-than-its-event', 'pending')
	`, event.ID, event.Seq); err != nil {
		t.Fatalf("write the intent: %v", err)
	}
	rig := newTimedRig(clocktest.New(created.Add(time.Hour)))
	rig.deps.Store = database
	found := &lookups{eventIntents: map[int64][]eventIntent{}}
	if err := loadEventIntents(ctx, database.Pool, []int64{event.ID}, found); err != nil {
		t.Fatalf("load the event's intents: %v", err)
	}
	due, err := New(rig.deps).loadDuePassIntents(ctx, false)
	if err != nil {
		t.Fatalf("load the pass's intents: %v", err)
	}
	batch := found.eventIntents[event.ID]
	if len(batch) != 1 || len(due) != 1 {
		t.Fatalf("the batch read %d intents and the pass %d, want one each", len(batch), len(due))
	}
	for reader, intent := range map[string]model.DeliveryIntent{"the event's batch": batch[0].intent, "the intent pass": due[0]} {
		if intent.EventCreatedAt == nil || !intent.EventCreatedAt.Equal(created) || !intent.CreatedAt.After(created.Add(time.Minute)) {
			t.Fatalf("%s read the event's created_at as %v and the intent's as %v, want %v and one an hour later", reader, intent.EventCreatedAt, intent.CreatedAt, created)
		}
		intentFence(rig.deps, uuid.Nil, intent).Delivered(sendSession)
	}
	if count, sum, _ := sendSeries(t, rig.registry, sendSession, "1"); count != 2 || sum != 2*time.Hour.Seconds() {
		t.Fatalf("the two sends were observed %v times summing %v s, want 2 of an hour each", count, sum)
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
			c := oneSend(eventCreated(1, fixtureTime), destination{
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

// A record that moves an event to published counts it once, however many recipient rows it writes
// beside it, and a later record of the same event, by another process, counts nothing. Two records of one event that overlap - a third connection holds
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
	record := func(event model.Event, counter *metrics.Counter, recipients ...eventRecipient) error {
		_, err := recordBatch(ctx, Deps{Store: database, EventsPublished: counter}, []outcome{{id: event.ID, state: published, recipients: recipients}}, uuid.New(), graphWrite{})
		return err
	}
	closed := message("closed")
	firstRegistry, firstCounter := publishedCounter()
	secondRegistry, secondCounter := publishedCounter()
	var recipients []eventRecipient
	for place, session := range []string{"counted-1", "counted-2", "counted-3"} {
		recipients = append(recipients, eventRecipient{Kind: model.RecipientKindSession, Addressee: session, Reason: model.RecipientReasonRoute, Place: place + 1})
	}
	if err := record(closed, firstCounter, recipients...); err != nil {
		t.Fatalf("the first record: %v", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from event_recipients where event_id = $1 and addressee like 'counted-%'`, closed.ID).Scan(&rows); err != nil || rows != len(recipients) {
		t.Fatalf("the first record wrote %d of its %d recipient rows (%v)", rows, len(recipients), err)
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

// Two processes record the same two events while the publisher hold changes hands. The plain record
// waits for the first event's row, which a third connection holds, before the other one starts. The
// other one refuses a session's address of the second event, which its statement reads apart.
func TestTwoRecordsOfTheSameEventsLockThemInOneOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	message := func(body string) int64 {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body},
		}).ID
	}
	first, second := message("first"), message("second")
	locker, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the first row's holder: %v", err)
	}
	defer locker.Rollback(context.WithoutCancel(ctx))
	if _, err := locker.Exec(ctx, `select 1 from events where id = $1 for update`, first); err != nil {
		t.Fatalf("lock the first event's row: %v", err)
	}
	errs := make(chan error, 2)
	const refused = "notifications.agent.*"
	for index, record := range []struct {
		what     string
		outcomes []outcome
	}{
		{"the plain record", []outcome{{id: first, state: published}, {id: second, state: published}}},
		{"the record of a first refused address", []outcome{
			{id: first, state: published, reached: []string{"notifications.agent.reached"}},
			{id: second, state: published, refused: []refusedDestination{{subject: refused, err: invalidDirectSubject}}},
		}},
	} {
		_, counter := publishedCounter()
		go func() {
			_, err := recordBatch(ctx, Deps{Store: database, EventsPublished: counter}, record.outcomes, uuid.New(), graphWrite{})
			if err != nil {
				err = fmt.Errorf("%s: %w", record.what, err)
			}
			errs <- err
		}()
		testwait.Until(t, record.what+" to wait for a row", func() (int, bool) {
			waiting, err := storetest.CountLockWaits(ctx, database, "%")
			if err != nil {
				t.Fatalf("count the lock waits: %v", err)
			}
			return waiting, waiting > index
		})
	}
	if err := locker.Commit(ctx); err != nil {
		t.Fatalf("release the first event's row: %v", err)
	}
	for range 2 {
		if err := testwait.Receive(t, "a record to return", errs); err != nil {
			t.Errorf("two records of the same events: %v", err)
		}
	}
}

// The publisher keeps its hold and its oldest-unsent gauge while its sends to NATS are held, so a
// stalled delivery shows twice: the gauge served on /metrics rises past 10 while the send waits,
// and once the send goes through it is observed at more than 10 s from its event's created_at, to
// the moment the outbox reads its answer.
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
	publisher := &heldPublisher{}
	outbox := New(withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener,
		Metrics: registry, SendTimes: NewSendTimes(registry), clock: fake.Now}))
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
	gauge := float64(0)
	for {
		fake.Set(tick)
		fake.AwaitArmedAt(t, "the gauge's tick after its read at "+tick.Format(time.RFC3339Nano), tick.Add(oldestUnsentReadEvery))
		gauge = metricValue(t, registry, OldestUnsentMetric)
		if tick.Sub(event.CreatedAt) >= 10*time.Second && gauge >= 11 {
			break
		}
		if tick.Sub(event.CreatedAt) > 35*time.Second {
			t.Fatalf("the send held %s: /metrics serves %s at %v, want it at 11 or more while the send waits", tick.Sub(event.CreatedAt), OldestUnsentMetric, gauge)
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

// A copy whose hour on a role's kept lane ended is kept again by the expiry pass, an hour or more
// after its event, and that keep is observed under role_kept at the event's whole age, not at the
// short time since the pass read it.
func TestAnExpiredKeptCopysKeepIsTimedFromItsEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-timed"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	created := time.Now().Add(-61 * time.Minute).Truncate(time.Millisecond)
	if _, err := rig.database.Pool.Exec(ctx, `update events set created_at = $2 where id = $1`, event.ID, created); err != nil {
		t.Fatalf("age the event: %v", err)
	}
	registry := metrics.New()
	deps := rig.deps()
	deps.SendTimes = NewSendTimes(registry)
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies after the scan, want 1", role, len(lane))
	}
	beforeCount, beforeSum, _ := sendSeries(t, registry, sendRoleKept, "60")
	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})
	if lane := keptLane(t, rig.client, role); len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies after the expiry pass, want the copy kept again", role, len(lane))
	}
	count, sum, _ := sendSeries(t, registry, sendRoleKept, "60")
	if took, age := sum-beforeSum, time.Since(created).Seconds(); count-beforeCount != 1 || took < 61*60 || took > age {
		t.Fatalf("the keep again was observed %v times at %v s, want once at its event's age, between %v and %v s", count-beforeCount, took, 61*60, age)
	}
}
