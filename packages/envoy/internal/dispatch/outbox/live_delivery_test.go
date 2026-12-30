package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type timedAnswer struct {
	answer chan error
	given  func()
}

// timedSender holds each send until acknowledge answers it, and keeps the time of its clock then as when
// the bus read the acknowledgement.
type timedSender struct {
	bustest.NoBatches
	clock *clocktest.Fake
	sent  chan string

	mu   sync.Mutex
	held map[string][]timedAnswer
	read map[<-chan error]time.Time
}

func newTimedSender(clock *clocktest.Fake) *timedSender {
	return &timedSender{clock: clock, sent: make(chan string, 16), held: map[string][]timedAnswer{}, read: map[<-chan error]time.Time{}}
}

func (s *timedSender) take(subject string, given func()) <-chan error {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := make(chan error, 1)
	s.held[subject] = append(s.held[subject], timedAnswer{answer: answer, given: given})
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
	send := s.held[subject][0]
	s.held[subject] = s.held[subject][1:]
	s.read[send.answer] = s.clock.Now()
	send.answer <- nil
	send.given()
}

func (s *timedSender) PublishBatchAsync(_ context.Context, items []contracts.Envelope) bus.BatchSends {
	outcome := make(chan bus.BatchOutcome, 1)
	sends := bus.BatchSends{Outcome: outcome}
	left := len(items)
	for _, item := range items {
		sends.Answers = append(sends.Answers, s.take(item.Topic, func() {
			if left--; left == 0 {
				outcome <- bus.BatchOutcome{Sent: len(items), Stored: len(items)}
			}
		}))
	}
	return sends
}

func (s *timedSender) PublishAsync(item contracts.Envelope) <-chan error {
	return s.take(item.Topic, func() {})
}

func (s *timedSender) PublishStoredAsync(subject string, _ contracts.Envelope, _ string) <-chan error {
	return s.take(subject, func() {})
}

func (s *timedSender) Request(subject string, _ contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return s.take(subject, func() {})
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

func commitNotice(at time.Time, event model.Event) string {
	return fmt.Sprintf("[[%d,%d,%d]]", at.UnixMicro(), event.ID, event.CreatedAt.UnixMicro())
}

func recordPublished(t *testing.T, deps Deps, delivery *events.LiveDelivery, sender bus.Sender, closed []int64, owned ...*batchEvent) events.GroupTimes {
	t.Helper()
	group := delivery.Group()
	deps.observePublished(owned, closed, sender, group)
	var reported []events.GroupTimes
	group.Then(func(times events.GroupTimes) { reported = append(reported, times) })
	delivery.SendLast(context.Background(), nil)
	if len(reported) != 1 {
		t.Fatalf("the batch's deliveries were reported %d times, want once", len(reported))
	}
	return reported[0]
}

// An event is timed from its commit to the moment the bus read the last of its acknowledgements. The
// outbox reads each answer 20 s later here, since the settle of another owner holds it, and records the
// events another 30 s later, and neither wait is in the time, nor the hour by which created_at is before
// the commit. An event of two chains has the later acknowledgement, though the outbox reads the earlier one
// last. The items of a fast batch have the times of the acknowledgements that covered each.
func TestAnEventIsTimedToTheBusesReadOfItsLastAcknowledgement(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	topic, slowTopic := laneStateTopic("T-1"), laneStateTopic("T-2")
	const session = "notifications.agent.s1"
	type answer struct {
		subject string
		after   time.Duration
	}
	for _, row := range []struct {
		name    string
		events  int
		chains  func(owned []*batchEvent) []*chain
		answers []answer
		want    events.GroupTimes
		sum     float64
	}{
		{"a publish", 1, func(owned []*batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: topic}, owned...)}
		}, []answer{{topic, 3 * time.Second}}, events.GroupTimes{Timed: 1, TimedIDs: []int64{1}, Slowest: 3 * time.Second, SlowestID: 1}, 3},
		{"a forward to a role's holder", 1, func(owned []*batchEvent) []*chain {
			forward := &roleForward{holder: roleHolder, resolvedAt: begin}
			return []*chain{timedChain("T-1", destination{subject: roleTopic, role: "reviewer", forward: forward}, owned...)}
		}, []answer{{contracts.LegacyAgentSubject(roleHolder), 3 * time.Second}}, events.GroupTimes{Timed: 1, TimedIDs: []int64{1}, Slowest: 3 * time.Second, SlowestID: 1}, 3},
		{"a copy kept for a role", 1, func(owned []*batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: roleTopic, role: "reviewer", forward: &roleForward{keptFor: "reviewer"}}, owned...)}
		}, []answer{{bus.KeptRoleSubject("reviewer"), 3 * time.Second}}, events.GroupTimes{Timed: 1, TimedIDs: []int64{1}, Slowest: 3 * time.Second, SlowestID: 1}, 3},
		{"an event of two chains", 1, func(owned []*batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: topic}, owned...), timedChain("T-1", destination{subject: session}, owned...)}
		}, []answer{{session, 3 * time.Second}, {topic, 5 * time.Second}}, events.GroupTimes{Timed: 1, TimedIDs: []int64{1}, Slowest: 5 * time.Second, SlowestID: 1}, 5},
		{"a fast batch", 3, func(owned []*batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: topic}, owned...)}
		}, []answer{{topic, 3 * time.Second}, {topic, 4 * time.Second}, {topic, 4 * time.Second}}, events.GroupTimes{Timed: 3, TimedIDs: []int64{1, 2, 3}, Slowest: 4 * time.Second, SlowestID: 2}, 11},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			owned, closed := make([]*batchEvent, row.events), make([]int64, row.events)
			for i := range owned {
				closed[i] = int64(i + 1)
				owned[i] = eventCreated(closed[i], begin.Add(-time.Hour))
				delivery.Heard(commitNotice(begin, owned[i].event))
			}
			sender := newTimedSender(fake)
			chains := append([]*chain{timedChain("T-2", destination{subject: slowTopic}, eventCreated(100, begin))}, row.chains(owned)...)
			settling, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			settled := sync.OnceFunc(func() { close(release) })
			t.Cleanup(settled)
			go func() {
				defer close(done)
				sendChains(context.Background(), rig.deps, nil, uuid.Nil, sender, chains, func(owner string) {
					if owner == "T-2" {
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
			if got := recordPublished(t, rig.deps, delivery, sender, closed, owned...); !reflect.DeepEqual(got, row.want) {
				t.Errorf("the batch's deliveries are reported as %+v, want %+v", got, row.want)
			}
			if sum := metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`); sum != row.sum {
				t.Errorf("the histogram holds %v s, want %v", sum, row.sum)
			}
		})
	}
}

func TestARoleServicesAnswerTimesTheEventBeforeSettlement(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	for _, outcome := range []rolesend.Outcome{rolesend.Delivered, rolesend.Stored} {
		for _, row := range []struct {
			name    string
			topicAt time.Duration
			want    time.Duration
		}{
			{"the role alone", 0, 3 * time.Second},
			{"the role answers last", time.Second, 3 * time.Second},
			{"the topic answers last", 5 * time.Second, 5 * time.Second},
		} {
			t.Run(string(outcome)+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				fake := clocktest.New(begin)
				rig := newTimedRig(fake)
				registry := metrics.New()
				delivery := events.NewLiveDelivery(registry, fake)
				rig.broker.TimeDeliveries(delivery)
				event := eventCreated(1, begin.Add(-time.Hour))
				delivery.Heard(commitNotice(begin, event.event))
				forward := &roleForward{service: &serviceSend{role: "reviewer"}}
				roleChain := timedChain("T-1", destination{subject: roleTopic, role: "reviewer", forward: forward}, event)
				roleStarted, releaseRole := make(chan struct{}), make(chan struct{})
				answerRole := sync.OnceFunc(func() { close(releaseRole) })
				t.Cleanup(answerRole)
				rig.deps.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer {
					close(roleStarted)
					<-releaseRole
					return rolesend.Answer{Outcome: outcome, EventID: request.Envelope.EventID, Holder: roleHolder}
				})
				sender := newTimedSender(fake)
				slowTopic, topic := laneStateTopic("T-2"), laneStateTopic("T-1")
				chains := []*chain{
					timedChain("T-2", destination{subject: slowTopic}, eventCreated(100, begin)),
					roleChain,
				}
				if row.topicAt != 0 {
					chains = append(chains, timedChain("T-1", destination{subject: topic}, event))
				}
				settling, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
				releaseSettle := sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseSettle)
				go func() {
					defer close(done)
					sendChains(t.Context(), rig.deps, nil, uuid.Nil, sender, chains, func(owner string) {
						if owner == "T-2" {
							close(settling)
							<-release
						}
					})
				}()
				testwait.Receive(t, "the role send to start", roleStarted)
				for range len(chains) - 1 {
					testwait.Receive(t, "each plain send to start", sender.sent)
				}
				sender.acknowledge(t, slowTopic)
				testwait.Receive(t, "the other owner to start settling", settling)
				if row.topicAt != 0 && row.topicAt < 3*time.Second {
					fake.Set(begin.Add(row.topicAt))
					sender.acknowledge(t, topic)
				}
				fake.Set(begin.Add(3 * time.Second))
				answerRole()
				testwait.Until(t, "the role answer to wait unread", func() (int, bool) {
					count := len(roleChain.sends[0].answer)
					return count, count == 1
				})
				if row.topicAt > 3*time.Second {
					fake.Set(begin.Add(row.topicAt))
					sender.acknowledge(t, topic)
				}
				fake.Advance(20 * time.Second)
				releaseSettle()
				testwait.Receive(t, "the chains to finish", done)
				fake.Advance(30 * time.Second)
				want := events.GroupTimes{Timed: 1, TimedIDs: []int64{1}, Slowest: row.want, SlowestID: 1}
				if got := recordPublished(t, rig.deps, delivery, sender, []int64{1}, event); !reflect.DeepEqual(got, want) {
					t.Errorf("the event is reported as %+v, want %+v", got, want)
				}
				if sum := metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`); sum != row.want.Seconds() {
					t.Errorf("the histogram holds %v s, want %v", sum, row.want.Seconds())
				}
			})
		}
	}
}

func TestAKnownSendCannotHideAnUnknownRoleServiceAnswer(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name   string
		answer *serviceAnswer
	}{
		{"no answer", nil},
		{"delivered without a time", &serviceAnswer{Answer: rolesend.Answer{Outcome: rolesend.Delivered}}},
		{"stored without a time", &serviceAnswer{Answer: rolesend.Answer{Outcome: rolesend.Stored}}},
		{"unavailable with a time", &serviceAnswer{Answer: rolesend.Answer{Outcome: rolesend.Unavailable}, at: begin}},
		{"not sent with a time", &serviceAnswer{Answer: rolesend.Answer{Outcome: rolesend.NotSent}, at: begin}},
		{"refused with a time", &serviceAnswer{Answer: rolesend.Answer{Outcome: rolesend.Refused}, at: begin}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := &serviceSend{}
			service.answered.Store(row.answer)
			event := eventCreated(1, begin)
			event.sends = []*chainSend{
				{event: event, state: reached, relayedAt: begin.Add(time.Second)},
				{event: event, state: reached, dest: destination{forward: &roleForward{service: service}}},
			}
			if at, known := event.acknowledgedAt(nil); known || !at.IsZero() {
				t.Fatalf("the event has acknowledgement time %v, known %v, want no known time", at, known)
			}
		})
	}
}

// The send of a delivery intent is timed when the relay reads the listener's answer, 3 s after the commit,
// and not once the relay has settled the intent 20 s later. An event with an intent that settled with nothing
// delivered has no known last acknowledgement, whatever the bus answered for its other send, so it is
// counted as untimed and is not in the batch's group.
func TestAnIntentsSendIsTimedToItsListenersAnswer(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name      string
		delivered bool
		published bool
		want      events.GroupTimes
		untimed   float64
	}{
		{"the listener took the send", true, false, events.GroupTimes{Timed: 1, TimedIDs: []int64{1}, Slowest: 3 * time.Second, SlowestID: 1}, 0},
		{"nothing was delivered", false, false, events.GroupTimes{}, 1},
		{"nothing was delivered beside a publish that the bus acknowledged", false, true, events.GroupTimes{}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			event := eventCreated(1, begin.Add(-time.Hour))
			delivery.Heard(commitNotice(begin, event.event))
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
				return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
			}
			sender := newTimedSender(fake)
			testwait.Receive(t, "the intent's relay to settle", runChains(rig.deps, sender, []*chain{
				timedChain("T-1", destination{subject: intentSubject(intent.ID), intent: &intent}, event),
			}))
			if row.published {
				event.sends = append(event.sends, &chainSend{
					event: event, dest: destination{subject: laneStateTopic("T-1")}, state: reached, busAnswer: sender.PublishAsync(event.item),
				})
				sender.acknowledge(t, event.item.Topic)
			}
			if got := recordPublished(t, rig.deps, delivery, sender, []int64{1}, event); !reflect.DeepEqual(got, row.want) {
				t.Errorf("the event is reported as %+v, want %+v", got, row.want)
			}
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != row.untimed {
				t.Errorf("%v events are counted as untimed, want %v", got, row.untimed)
			}
		})
	}
}

// Only the events that this record closed are timed, whatever the batch made of them: another process's
// record can have closed an event first, and a record whose hold is lost leaves a fast batch's event open.
func TestEachEventTheRecordMarksIsTimed(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name   string
		closed []int64
		want   events.GroupTimes
	}{
		{"both events", []int64{1, 2}, events.GroupTimes{Timed: 2, TimedIDs: []int64{1, 2}, Slowest: 2 * time.Second, SlowestID: 2}},
		{"the event of a single send alone", []int64{1}, events.GroupTimes{Timed: 1, TimedIDs: []int64{1}, Slowest: time.Second, SlowestID: 1}},
		{"the event of a fast batch alone", []int64{2}, events.GroupTimes{Timed: 1, TimedIDs: []int64{2}, Slowest: 2 * time.Second, SlowestID: 2}},
		{"neither event", nil, events.GroupTimes{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			delivery := events.NewLiveDelivery(metrics.New(), fake)
			rig.broker.TimeDeliveries(delivery)
			sender := newTimedSender(fake)
			topic := laneStateTopic("T-1")
			var settled []*batchEvent
			for _, state := range []outcome{
				{id: 1, state: published},
				{id: 2, state: published, batched: []string{topic}},
				{id: 3, state: backedOff},
			} {
				event := eventCreated(state.id, begin)
				delivery.Heard(commitNotice(begin, event.event))
				event.outcome = state
				event.sends = []*chainSend{{event: event, dest: destination{subject: topic}, state: reached, busAnswer: sender.PublishAsync(event.item)}}
				fake.Advance(time.Second)
				sender.acknowledge(t, event.item.Topic)
				settled = append(settled, event)
			}
			if got := recordPublished(t, rig.deps, delivery, sender, row.closed, settled...); !reflect.DeepEqual(got, row.want) {
				t.Errorf("the record's events are reported as %+v, want %+v", got, row.want)
			}
		})
	}
}

func lineFields(line string) map[string]string {
	fields := map[string]string{}
	for token := range strings.FieldsSeq(line) {
		if key, value, found := strings.Cut(token, "="); found {
			fields[key] = value
		}
	}
	return fields
}

func writtenFields(batch batchResult, times events.GroupTimes) map[string]string {
	var written strings.Builder
	slog.New(slog.NewTextHandler(&written, nil)).Info(sentBatchMessage, append(batch.sentLine(uuid.Nil), batch.commitToAck(times)...)...)
	return lineFields(written.String())
}

// eventSets is the events that each of the line's four id fields names. It fails t where an event is in two
// of them, or where they do not add up to the line's count of published events.
func eventSets(t *testing.T, fields map[string]string) map[string][]int64 {
	t.Helper()
	sets, seen := map[string][]int64{}, map[int64]string{}
	for _, name := range []string{"timed_ids", "unstamped_ids", "no_send_ids", "unacked_ids"} {
		text, written := fields[name]
		if !written {
			continue
		}
		for part := range strings.SplitSeq(text, ",") {
			first, last, ranged := strings.Cut(part, "-")
			if !ranged {
				last = first
			}
			from, fromErr := strconv.ParseInt(first, 10, 64)
			to, toErr := strconv.ParseInt(last, 10, 64)
			if fromErr != nil || toErr != nil || to < from {
				t.Fatalf("%s is %q, want ranges of event ids", name, text)
			}
			for id := from; id <= to; id++ {
				if other, twice := seen[id]; twice {
					t.Fatalf("event %d is in %s and in %s", id, other, name)
				}
				seen[id] = name
				sets[name] = append(sets[name], id)
			}
		}
	}
	if published := fields["published"]; published != strconv.Itoa(len(seen)) {
		t.Fatalf("the line counts %s published events and names %d", published, len(seen))
	}
	return sets
}

func TestTheLineNamesEachPublishedEventOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		batch batchResult
		times events.GroupTimes
		want  map[string]string
	}{
		{
			"every kind of event",
			batchResult{closed: []int64{9, 3, 1, 2, 7, 5, 8, 4}, noSend: []int64{8}},
			events.GroupTimes{
				Timed: 3, TimedIDs: []int64{3, 1, 2}, Slowest: 1500 * time.Microsecond, SlowestID: 2,
				Unstamped: []int64{5}, BeforeCommit: []int64{7}, BeforeCommitGap: 800 * time.Millisecond,
			},
			map[string]string{
				"first_id": "1", "last_id": "9",
				"timed_ids": "1-3", "unstamped_ids": "5,7", "no_send_ids": "8", "unacked_ids": "4,9",
				"max_commit_to_ack_ms": "1.5", "max_commit_to_ack_id": "2",
				"commit_to_ack_before_commit_ids": "7", "commit_to_ack_before_commit_gap_ms": "800",
			},
		},
		{
			"timed events alone",
			batchResult{closed: []int64{4, 6, 5}},
			events.GroupTimes{Timed: 3, TimedIDs: []int64{4, 5, 6}, Slowest: time.Second, SlowestID: 6},
			map[string]string{
				"first_id": "4", "last_id": "6", "timed_ids": "4-6", "max_commit_to_ack_ms": "1000", "max_commit_to_ack_id": "6",
			},
		},
		{
			"no timed event",
			batchResult{closed: []int64{4, 6}},
			events.GroupTimes{Unstamped: []int64{4}},
			map[string]string{"first_id": "4", "last_id": "6", "unstamped_ids": "4", "unacked_ids": "6"},
		},
		{
			"no published event", batchResult{sent: 1, firstID: 8, lastID: 9}, events.GroupTimes{},
			map[string]string{"first_id": "0", "last_id": "0"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fields := writtenFields(row.batch, row.times)
			eventSets(t, fields)
			for _, key := range []string{
				"first_id", "last_id",
				"timed_ids", "unstamped_ids", "no_send_ids", "unacked_ids", "max_commit_to_ack_ms", "max_commit_to_ack_id",
				"commit_to_ack_before_commit_ids", "commit_to_ack_before_commit_gap_ms",
			} {
				got, written := fields[key]
				if want, wanted := row.want[key]; got != want || written != wanted {
					t.Errorf("%s is %q (written %t), want %q (written %t)", key, got, written, want, wanted)
				}
			}
		})
	}
}

func TestAnEventNeededNoAnswerOnlyWhereItsOutcomeSaysSo(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	topic := laneStateTopic("T-1")
	acknowledged := &chainSend{state: reached, relayedAt: begin.Add(time.Second)}
	unknown := &chainSend{state: reached}
	refusal := &chainSend{state: refused, err: bus.ErrRefused}
	settledUnsent := &chainSend{state: reached, err: errIntentSettledUnsent}
	skippedCopy := &chainSend{state: skipped}
	skippedRole := &chainSend{state: reached, dest: destination{subject: roleTopic, forward: &roleForward{skip: "the role's holder is the event's actor"}}}
	reachedBefore := recordedSetOf([]string{topic})
	for _, row := range []struct {
		name     string
		event    batchEvent
		want     string
		observed float64
	}{
		{"no destination", batchEvent{}, "no_send_ids", 0},
		{"a relay settled without a send", batchEvent{sends: []*chainSend{settledUnsent}}, "unacked_ids", 0},
		{"a copy that a mention's delivery replaced", batchEvent{sends: []*chainSend{skippedCopy}}, "unacked_ids", 0},
		{"a role route with nothing to send", batchEvent{sends: []*chainSend{skippedRole}}, "unacked_ids", 0},
		{"those beside an acknowledged send", batchEvent{sends: []*chainSend{settledUnsent, skippedCopy, skippedRole, acknowledged}}, "unacked_ids", 0},
		{"a send whose answer has no time", batchEvent{sends: []*chainSend{unknown}}, "unacked_ids", 0},
		{"that send beside an acknowledged one", batchEvent{sends: []*chainSend{acknowledged, unknown}}, "unacked_ids", 0},
		{"that send beside a relay settled without one", batchEvent{sends: []*chainSend{settledUnsent, unknown}}, "unacked_ids", 0},
		{"a refused send", batchEvent{sends: []*chainSend{refusal}}, "unacked_ids", 0},
		{"a refused send beside an acknowledged one", batchEvent{sends: []*chainSend{acknowledged, refusal}}, "unacked_ids", 1},
		{"an invalid direct session", batchEvent{directRefusals: map[string]struct{}{topic: {}}}, "unacked_ids", 0},
		{"a destination that an earlier batch reached", batchEvent{delivered: reachedBefore}, "unacked_ids", 0},
		{"that destination beside a relay settled without a send", batchEvent{delivered: reachedBefore, sends: []*chainSend{settledUnsent}}, "unacked_ids", 0},
		{"that destination beside an acknowledged send", batchEvent{delivered: reachedBefore, sends: []*chainSend{acknowledged}}, "timed_ids", 1},
		{"a destination refused to an earlier batch beside an acknowledged send", batchEvent{
			pendingEvent: pendingEvent{refused: map[string]string{topic: "refused"}}, delivered: reachedBefore, sends: []*chainSend{acknowledged},
		}, "unacked_ids", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			event := row.event
			event.event = model.Event{ID: 1, CreatedAt: begin}
			delivery.Heard(commitNotice(begin, event.event))
			batch := batchResult{closed: []int64{1}, acknowledged: delivery.Group()}
			batch.noSend = rig.deps.observePublished([]*batchEvent{&event}, batch.closed, nil, batch.acknowledged)
			var times events.GroupTimes
			batch.acknowledged.Then(func(reported events.GroupTimes) { times = reported })
			delivery.SendLast(context.Background(), nil)
			if got, want := eventSets(t, writtenFields(batch, times)), (map[string][]int64{row.want: {1}}); !reflect.DeepEqual(got, want) {
				t.Errorf("the line names the event in %v, want %v", got, want)
			}
			if got := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`); got != row.observed {
				t.Errorf("the histogram holds %v deliveries, want %v", got, row.observed)
			}
			if got, want := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`), 1-row.observed; got != want {
				t.Errorf("the no_bus_answer counter holds %v events, want %v", got, want)
			}
		})
	}
}

// acknowledgingPublisher answers every send at once, as acknowledged at its clock's time. A send to failing
// fails, and the answers to the event untimed have no time.
type acknowledgingPublisher struct {
	publishOnly
	clock            *clocktest.Fake
	sent             chan struct{}
	failing, untimed string

	mu   sync.Mutex
	read map[<-chan error]time.Time
}

func newAcknowledgingPublisher(clock *clocktest.Fake) *acknowledgingPublisher {
	return &acknowledgingPublisher{clock: clock, read: map[<-chan error]time.Time{}}
}

func (p *acknowledgingPublisher) WindowUntil(func() time.Time) envoybustest.Sender { return p }

func (p *acknowledgingPublisher) take(subject string, item contracts.Envelope) <-chan error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if subject == p.failing {
		return answered(fmt.Errorf("the test publisher fails each send to %q", subject))
	}
	answer := answered(nil)
	if item.SourceEventID != p.untimed {
		p.read[answer] = p.clock.Now()
	}
	if p.sent != nil {
		p.sent <- struct{}{}
	}
	return answer
}

func (p *acknowledgingPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return p.take(item.Topic, item)
}

func (p *acknowledgingPublisher) PublishStoredAsync(subject string, item contracts.Envelope, _ string) <-chan error {
	return p.take(subject, item)
}

func (p *acknowledgingPublisher) Request(subject string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return p.take(subject, item)
}

func (p *acknowledgingPublisher) AcknowledgedAt(answer <-chan error) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.read[answer]
}

func timedMessage(issue string) model.Event {
	return model.Event{
		IssueKey: new(issue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(issue), Body: "Timed."},
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestTheSentBatchLineIsWrittenOnceItsEventsHaveTheirCommitTimes(t *testing.T) {
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	commits := []time.Duration{-100 * time.Millisecond, -700 * time.Millisecond, -300 * time.Millisecond, -200 * time.Millisecond}
	oneOwner, twoOwners := []string{"T-1", "T-1", "T-1", "T-1"}, []string{"T-1", "T-2", "T-1", "T-2"}
	const noMessage = ""
	every := map[string][]int{"timed_ids": {0, 1, 2, 3}}
	for _, row := range []struct {
		name            string
		issues          []string
		gap             bool
		early           int
		late            bool
		untimed         bool
		commits         []time.Duration
		sent            string
		maximum         string
		slowest         int
		beforeCommit    []int
		beforeCommitGap string
		want            map[string][]int
	}{
		{name: "one-owner", issues: oneOwner, early: 4, sent: "4", maximum: "750", slowest: 1, want: every},
		{name: "two-owners", issues: twoOwners, early: 4, sent: "4", maximum: "750", slowest: 1, want: every},
		{name: "two-owners-gap", issues: twoOwners, gap: true, early: 4, sent: "4", maximum: "750", slowest: 1, want: every},
		{name: "two-owners-late-commit-times", issues: twoOwners, early: 1, late: true, sent: "4", maximum: "750", slowest: 1, want: every},
		{name: "one-unstamped", issues: twoOwners, early: 3, sent: "4", maximum: "750", slowest: 1,
			want: map[string][]int{"timed_ids": {0, 1, 2}, "unstamped_ids": {3}}},
		{name: "one-with-no-message", issues: []string{"T-1", "T-2", noMessage, "T-1"}, early: 4, sent: "3", maximum: "750", slowest: 1,
			want: map[string][]int{"timed_ids": {0, 1, 3}, "no_send_ids": {2}}},
		{name: "all-with-no-message", issues: []string{noMessage, noMessage, noMessage, noMessage}, early: 4, sent: "0",
			want: map[string][]int{"no_send_ids": {0, 1, 2, 3}}},
		{name: "two-nonadjacent-acknowledged-before-commit", issues: twoOwners, early: 4, sent: "4", maximum: "350", slowest: 2,
			commits:      []time.Duration{-100 * time.Millisecond, 475500 * time.Microsecond, -300 * time.Millisecond, 275500 * time.Microsecond},
			beforeCommit: []int{1, 3}, beforeCommitGap: "425.5",
			want: map[string][]int{"timed_ids": {0, 2}, "unstamped_ids": {1, 3}}},
		{name: "one-missing-acknowledgement-time", issues: twoOwners, early: 4, untimed: true, sent: "4", maximum: "750", slowest: 1,
			want: map[string][]int{"timed_ids": {0, 1, 3}, "unacked_ids": {2}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			broker := events.NewBroker()
			fake := clocktest.New(begin)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			broker.TimeDeliveries(delivery)
			seedIssue(t, database, "T-1", nil)
			seedSecondIssue(t, database, "T-2")
			var written []model.Event
			var ids []int64
			for i, issue := range row.issues {
				if row.gap && i == 2 {
					if _, err := database.Pool.Exec(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`); err != nil {
						t.Fatalf("take an event id: %v", err)
					}
				}
				event := timedMessage(issue)
				if issue == noMessage {
					event = model.Event{
						Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
						Payload: model.PriorityEventPayload{ID: "timed", Change: model.PriorityCreated},
					}
				}
				written = append(written, appendEvent(t, database, broker, event))
				ids = append(ids, written[i].ID)
			}
			wantSpan := int64(4)
			if row.gap {
				wantSpan = 5
			}
			if span := ids[3] - ids[0] + 1; span != wantSpan {
				t.Fatalf("the events' ids %v span %d, want %d", ids, span, wantSpan)
			}
			commitTimes := commits
			if row.commits != nil {
				commitTimes = row.commits
			}
			hear := func(from, to int) {
				for i := from; i < to; i++ {
					delivery.Heard(commitNotice(begin.Add(commitTimes[i]), written[i]))
				}
			}
			hear(0, row.early)
			fake.Advance(50 * time.Millisecond)
			observed := 0
			want := map[string][]int64{}
			for field, indexes := range row.want {
				for _, index := range indexes {
					want[field] = append(want[field], ids[index])
					if field == "timed_ids" && index < row.early {
						observed++
					}
				}
			}

			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			process, stop := context.WithCancel(ctx)
			var job sync.WaitGroup
			job.Go(func() { delivery.Run(process, database.Pool) })
			defer job.Wait()
			defer stop()
			publisher := newAcknowledgingPublisher(fake)
			if row.untimed {
				publisher.untimed = strconv.FormatInt(ids[2], 10)
			}
			defer runOn(t, outboxOn(database, publisher, broker))()

			waitFor(t, "every event to be recorded as published", func() bool {
				for _, id := range ids {
					if publishedAt(t, database, id) == nil {
						return false
					}
				}
				return metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`) == float64(observed)
			})
			lines := func() string { return logged.Lines(sentBatchMessage) }
			pass := func(late time.Duration) {
				next := fake.AwaitArmed(t, "the next pass of the commit stamps job", 1)[0]
				fake.Set(next.Add(late))
			}
			if row.early < 4 {
				for range 5 {
					pass(0)
				}
				if early := lines(); early != "" {
					t.Fatalf("the outbox wrote the line before each commit time came:\n%s", early)
				}
			}
			var late time.Duration
			if row.late {
				hear(row.early, 4)
			} else if row.early < 4 {
				late = time.Minute
			}
			testwait.Until(t, "every published event's batch line", func() (string, bool) {
				pass(late)
				published := 0
				for line := range strings.Lines(lines()) {
					count, err := strconv.Atoi(lineFields(line)["published"])
					if err != nil {
						t.Fatalf("the batch's published count is not an integer: %v", err)
					}
					published += count
				}
				return logged.String(), published >= len(ids)
			})
			for range 3 {
				pass(0)
			}
			t.Logf("%s holds events %v", row.name, ids)
			gotSets, seen := map[string][]int64{}, map[int64]bool{}
			sent, published := 0, 0
			for line := range strings.Lines(lines()) {
				t.Logf("%s wrote: %s", row.name, strings.TrimSuffix(line, "\n"))
				fields := lineFields(line)
				sets := eventSets(t, fields)
				var firstID, lastID int64
				for field, members := range sets {
					for _, id := range members {
						if seen[id] {
							t.Fatalf("event %d appears in more than one batch line:\n%s", id, lines())
						}
						seen[id] = true
						gotSets[field] = append(gotSets[field], id)
						if firstID == 0 || id < firstID {
							firstID = id
						}
						lastID = max(lastID, id)
					}
				}
				for key, total := range map[string]*int{"sent": &sent, "published": &published} {
					n, err := strconv.Atoi(fields[key])
					if err != nil {
						t.Fatalf("the batch's %s is not an integer: %v", key, err)
					}
					*total += n
				}
				for key, value := range map[string]string{
					"first_id": strconv.FormatInt(firstID, 10), "last_id": strconv.FormatInt(lastID, 10),
				} {
					if fields[key] != value {
						t.Errorf("the line gives %s as %q, want %q:\n%s", key, fields[key], value, line)
					}
				}
				wantTiming := map[string]string{}
				if len(sets["timed_ids"]) > 0 {
					wantTiming["max_commit_to_ack_ms"] = row.maximum
					wantTiming["max_commit_to_ack_id"] = strconv.FormatInt(ids[row.slowest], 10)
				}
				if len(row.beforeCommit) > 0 {
					var beforeCommit []string
					for _, index := range row.beforeCommit {
						beforeCommit = append(beforeCommit, strconv.FormatInt(ids[index], 10))
					}
					wantTiming["commit_to_ack_before_commit_ids"] = strings.Join(beforeCommit, ",")
					wantTiming["commit_to_ack_before_commit_gap_ms"] = row.beforeCommitGap
				}
				for _, key := range []string{
					"max_commit_to_ack_ms", "max_commit_to_ack_id",
					"commit_to_ack_before_commit_ids", "commit_to_ack_before_commit_gap_ms",
				} {
					got, written := fields[key]
					if value, wanted := wantTiming[key]; got != value || written != wanted {
						t.Errorf("the line gives %s as %q (written %t), want %q (written %t):\n%s",
							key, got, written, value, wanted, line)
					}
				}
			}
			if strconv.Itoa(sent) != row.sent || published != len(ids) {
				t.Errorf("the batch lines count %d sent and %d published, want %s and %d:\n%s",
					sent, published, row.sent, len(ids), lines())
			}
			for field := range gotSets {
				slices.Sort(gotSets[field])
			}
			if !reflect.DeepEqual(gotSets, want) {
				t.Errorf("the lines name %v, want %v:\n%s", gotSets, want, lines())
			}
		})
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestTheLineOfALaterBatchTimesAnEventSentAgain(t *testing.T) {
	ctx := context.Background()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	database := storetest.Open(t)
	broker := events.NewBroker()
	fake := clocktest.New(begin)
	delivery := events.NewLiveDelivery(metrics.New(), fake)
	broker.TimeDeliveries(delivery)
	seedIssue(t, database, "T-1", nil)
	seedSecondIssue(t, database, "T-2")
	once, again := appendEvent(t, database, broker, timedMessage("T-1")), appendEvent(t, database, broker, timedMessage("T-2"))
	const attemptsWithALongBackOff = 5
	if _, err := database.Pool.Exec(ctx, `update events set attempt_count = $2 where id = $1`, again.ID, attemptsWithALongBackOff); err != nil {
		t.Fatalf("count earlier attempts of event %d: %v", again.ID, err)
	}
	publisher := newAcknowledgingPublisher(fake)
	outbox := holding(t, withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker}))
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	for _, scan := range []struct {
		name, failing string
		sent, slowest string
		timed         model.Event
	}{
		{"first-try-of-a-retried-event", contracts.DispatchIssueSubject("TT", "T-2", "message.created"), "2", "300", once},
		{"retry-of-that-event", "", "1", "600", again},
	} {
		if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = null where id = $1`, again.ID); err != nil {
			t.Fatalf("make event %d due: %v", again.ID, err)
		}
		delivery.Heard(commitNotice(begin, once))
		delivery.Heard(commitNotice(begin, again))
		fake.Advance(300 * time.Millisecond)
		publisher.failing = scan.failing
		before := logged.Lines(sentBatchMessage)
		outbox.scan(ctx, unfenced{})
		delivery.SendLast(ctx, nil)
		line := strings.TrimPrefix(logged.Lines(sentBatchMessage), before)
		t.Logf("%s holds events %v", scan.name, []int64{once.ID, again.ID})
		t.Logf("%s wrote: %s", scan.name, strings.TrimSuffix(line, "\n"))
		if strings.Count(line, "\n") != 1 {
			t.Fatalf("%s: the outbox wrote %d lines, want one:\n%s", scan.name, strings.Count(line, "\n"), line)
		}
		fields := lineFields(line)
		if fields["sent"] != scan.sent || fields["max_commit_to_ack_ms"] != scan.slowest {
			t.Errorf("%s: the line has sent %s and a maximum of %s ms, want %s and %s:\n%s",
				scan.name, fields["sent"], fields["max_commit_to_ack_ms"], scan.sent, scan.slowest, line)
		}
		if want := strconv.FormatInt(scan.timed.ID, 10); fields["first_id"] != want || fields["last_id"] != want {
			t.Errorf("%s: the line spans %s to %s, want only newly published event %s:\n%s",
				scan.name, fields["first_id"], fields["last_id"], want, line)
		}
		if got, want := eventSets(t, fields), (map[string][]int64{"timed_ids": {scan.timed.ID}}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the line names %v, want %v:\n%s", scan.name, got, want, line)
		}
	}
	if reached := readEventRow(t, database, again.ID).destinations; len(reached) != 2 {
		t.Errorf("event %d reached %v, want one topic in each batch", again.ID, reached)
	}
}
