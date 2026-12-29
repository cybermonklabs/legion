package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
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

func commitNotice(at time.Time, id int64) string { return fmt.Sprintf("[[%d,%d]]", at.UnixMicro(), id) }

func recordPublished(t *testing.T, deps Deps, delivery *events.LiveDelivery, sender bus.Sender, owned ...*batchEvent) events.GroupTimes {
	t.Helper()
	for _, event := range owned {
		event.outcome = outcome{id: event.event.ID, state: published}
	}
	group := delivery.Group()
	deps.observePublished(owned, true, sender, group)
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
		}, []answer{{topic, 3 * time.Second}}, events.GroupTimes{Timed: 1, Slowest: 3 * time.Second, SlowestID: 1}, 3},
		{"a forward to a role's holder", 1, func(owned []*batchEvent) []*chain {
			forward := &roleForward{holder: roleHolder, resolvedAt: begin}
			return []*chain{timedChain("T-1", destination{subject: roleTopic, role: "reviewer", forward: forward}, owned...)}
		}, []answer{{contracts.LegacyAgentSubject(roleHolder), 3 * time.Second}}, events.GroupTimes{Timed: 1, Slowest: 3 * time.Second, SlowestID: 1}, 3},
		{"a copy kept for a role", 1, func(owned []*batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: roleTopic, role: "reviewer", forward: &roleForward{keptFor: "reviewer"}}, owned...)}
		}, []answer{{bus.KeptRoleSubject("reviewer"), 3 * time.Second}}, events.GroupTimes{Timed: 1, Slowest: 3 * time.Second, SlowestID: 1}, 3},
		{"an event of two chains", 1, func(owned []*batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: topic}, owned...), timedChain("T-1", destination{subject: session}, owned...)}
		}, []answer{{session, 3 * time.Second}, {topic, 5 * time.Second}}, events.GroupTimes{Timed: 1, Slowest: 5 * time.Second, SlowestID: 1}, 5},
		{"a fast batch", 3, func(owned []*batchEvent) []*chain {
			return []*chain{timedChain("T-1", destination{subject: topic}, owned...)}
		}, []answer{{topic, 3 * time.Second}, {topic, 4 * time.Second}, {topic, 4 * time.Second}}, events.GroupTimes{Timed: 3, Slowest: 4 * time.Second, SlowestID: 2}, 11},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, fake)
			rig.broker.TimeDeliveries(delivery)
			owned := make([]*batchEvent, row.events)
			for i := range owned {
				owned[i] = eventCreated(int64(i+1), begin.Add(-time.Hour))
				delivery.Heard(commitNotice(begin, int64(i+1)))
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
			if got := recordPublished(t, rig.deps, delivery, sender, owned...); !reflect.DeepEqual(got, row.want) {
				t.Errorf("the batch's deliveries are reported as %+v, want %+v", got, row.want)
			}
			if sum := metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`); sum != row.sum {
				t.Errorf("the histogram holds %v s, want %v", sum, row.sum)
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
		{"the listener took the send", true, false, events.GroupTimes{Timed: 1, Slowest: 3 * time.Second, SlowestID: 1}, 0},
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
			delivery.Heard(commitNotice(begin, 1))
			event := eventCreated(1, begin.Add(-time.Hour))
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
			if got := recordPublished(t, rig.deps, delivery, sender, event); !reflect.DeepEqual(got, row.want) {
				t.Errorf("the event is reported as %+v, want %+v", got, row.want)
			}
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != row.untimed {
				t.Errorf("%v events are counted as untimed, want %v", got, row.untimed)
			}
		})
	}
}

// Every event that the record marks published is timed. A record that finds the hold another process's still
// marks an event of single sends, and no event of a fast batch.
func TestEachEventTheRecordMarksIsTimed(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name  string
		holds bool
		timed int
	}{
		{"the hold is this process's", true, 2},
		{"the hold is another process's", false, 1},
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
			for id, state := range map[int64]outcome{
				1: {id: 1, state: published},
				2: {id: 2, state: published, batched: []string{topic}},
				3: {id: 3, state: backedOff},
			} {
				delivery.Heard(commitNotice(begin, id))
				event := eventCreated(id, begin)
				event.outcome = state
				event.sends = []*chainSend{{event: event, dest: destination{subject: topic}, state: reached, busAnswer: sender.PublishAsync(event.item)}}
				settled = append(settled, event)
			}
			for range settled {
				sender.acknowledge(t, "")
			}
			group := delivery.Group()
			rig.deps.observePublished(settled, row.holds, sender, group)
			var got events.GroupTimes
			group.Then(func(times events.GroupTimes) { got = times })
			delivery.SendLast(context.Background(), nil)
			if got.Timed != row.timed {
				t.Errorf("%d events are timed, want %d: %+v", got.Timed, row.timed, got)
			}
		})
	}
}

// The line gives a maximum only where the batch's group timed every event that the batch sent: a count of
// timed events that equals the sent ones by chance, with others left out, gives none.
func TestTheLineHasAMaximumOnlyWhereEverySentEventIsTimed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		times events.GroupTimes
		want  []any
	}{
		{"every sent event", events.GroupTimes{Timed: 3, Slowest: 1500 * time.Microsecond, SlowestID: 8},
			[]any{"max_commit_to_ack_ms", 1.5, "max_commit_to_ack_id", int64(8), "commit_to_ack_sent_stamped", 3}},
		{"one sent event is not in the group", events.GroupTimes{Timed: 2, Slowest: time.Second, SlowestID: 8},
			[]any{"commit_to_ack_sent_stamped", 2}},
		{"as many as sent, and one with no commit time", events.GroupTimes{Timed: 3, Slowest: time.Second, SlowestID: 8, Unstamped: []int64{9}},
			[]any{"commit_to_ack_sent_stamped", 3, "commit_to_ack_unstamped", 1, "commit_to_ack_unstamped_ids", []int64{9}}},
		{"as many as sent, and one acknowledged before its commit time", events.GroupTimes{Timed: 3, Slowest: time.Second, SlowestID: 8, BeforeCommit: []int64{9}},
			[]any{"commit_to_ack_sent_stamped", 3, "commit_to_ack_before_commit_ids", []int64{9}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := (batchResult{sent: 3}).commitToAck(row.times); !reflect.DeepEqual(got, row.want) {
				t.Errorf("the line says %v, want %v", got, row.want)
			}
		})
	}
}

// acknowledgingPublisher answers every send at once, as acknowledged at its clock's time.
type acknowledgingPublisher struct {
	publishOnly
	clock *clocktest.Fake

	mu   sync.Mutex
	read map[<-chan error]time.Time
}

func (p *acknowledgingPublisher) WindowUntil(func() time.Time) envoybustest.Sender { return p }

func (p *acknowledgingPublisher) take() <-chan error {
	p.mu.Lock()
	defer p.mu.Unlock()
	answer := answered(nil)
	p.read[answer] = p.clock.Now()
	return answer
}

func (p *acknowledgingPublisher) PublishAsync(contracts.Envelope) <-chan error { return p.take() }

func (p *acknowledgingPublisher) PublishStoredAsync(string, contracts.Envelope, string) <-chan error {
	return p.take()
}

func (p *acknowledgingPublisher) Request(string, contracts.Envelope, envoybustest.RequestOptions) <-chan error {
	return p.take()
}

func (p *acknowledgingPublisher) AcknowledgedAt(answer <-chan error) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.read[answer]
}

// The outbox writes a batch's line once, and only when each event that it published has its commit time.
// The line names the slowest event over every owner of the batch, from its commit to its acknowledgement,
// and gives the ids and the count as they are where another writer took an id between them. Where a commit
// time does not come within its minute, the line says how many did not and names their events, and gives no
// maximum. The wait for a commit time holds up no record.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestTheSentBatchLineIsWrittenOnceItsEventsHaveTheirCommitTimes(t *testing.T) {
	begin := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	commits := []time.Duration{-100 * time.Millisecond, -700 * time.Millisecond, -300 * time.Millisecond, -200 * time.Millisecond}
	oneOwner, twoOwners := []string{"T-1", "T-1", "T-1", "T-1"}, []string{"T-1", "T-2", "T-1", "T-2"}
	complete := func(ids []int64) string {
		return fmt.Sprintf(" max_commit_to_ack_ms=750 max_commit_to_ack_id=%d commit_to_ack_sent_stamped=4\n", ids[1])
	}
	for _, row := range []struct {
		name   string
		issues []string
		gap    bool
		early  int
		late   bool
		want   func(ids []int64) string
	}{
		{"one-owner", oneOwner, false, 4, false, complete},
		{"two-owners", twoOwners, false, 4, false, complete},
		{"two-owners-gap", twoOwners, true, 4, false, complete},
		{"two-owners-late-commit-times", twoOwners, false, 1, true, complete},
		{"one-unstamped", twoOwners, false, 3, false, func(ids []int64) string {
			return fmt.Sprintf(" commit_to_ack_sent_stamped=3 commit_to_ack_unstamped=1 commit_to_ack_unstamped_ids=[%d]\n", ids[3])
		}},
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
			if _, err := database.Pool.Exec(ctx, `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('T-2', 'TT', 2, 'Other issue', '{"kind":"user","id":"alice"}', 'V')
			`); err != nil {
				t.Fatalf("create the other issue: %v", err)
			}
			var ids []int64
			for i, issue := range row.issues {
				if row.gap && i == 2 {
					if _, err := database.Pool.Exec(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`); err != nil {
						t.Fatalf("take an event id: %v", err)
					}
				}
				ids = append(ids, appendEvent(t, database, broker, model.Event{
					IssueKey: new(issue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.Message{ID: uuid.NewString(), IssueKey: new(issue), Body: "Timed."},
				}).ID)
			}
			wantSpan := int64(4)
			if row.gap {
				wantSpan = 5
			}
			if span := ids[3] - ids[0] + 1; span != wantSpan {
				t.Fatalf("the events' ids %v span %d, want %d", ids, span, wantSpan)
			}
			hear := func(from, to int) {
				for i := from; i < to; i++ {
					delivery.Heard(commitNotice(begin.Add(commits[i]), ids[i]))
				}
			}
			hear(0, row.early)
			fake.Advance(50 * time.Millisecond)

			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			process, stop := context.WithCancel(ctx)
			var job sync.WaitGroup
			job.Go(func() { delivery.Run(process, database.Pool) })
			defer job.Wait()
			defer stop()
			publisher := &acknowledgingPublisher{clock: fake, read: map[<-chan error]time.Time{}}
			defer runOn(t, outboxOn(database, publisher, broker))()

			waitFor(t, "every event to be recorded as published", func() bool {
				for _, id := range ids {
					if publishedAt(t, database, id) == nil {
						return false
					}
				}
				return metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`) == float64(row.early)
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
			testwait.Until(t, "the batch's line", func() (string, bool) {
				pass(late)
				return logged.String(), lines() != ""
			})
			for range 3 {
				pass(0)
			}
			line := lines()
			t.Logf("%s wrote: %s", row.name, strings.TrimSuffix(line, "\n"))
			if strings.Count(line, "\n") != 1 {
				t.Errorf("the outbox wrote the batch's line %d times, want once:\n%s", strings.Count(line, "\n"), line)
			}
			if span := fmt.Sprintf(" sent=4 published=4 first_id=%d last_id=%d started=", ids[0], ids[3]); !strings.Contains(line, span) {
				t.Errorf("the line lacks %q:\n%s", span, line)
			}
			if want := row.want(ids); !strings.HasSuffix(line, want) {
				t.Errorf("the line does not end in %q:\n%s", want, line)
			}
		})
	}
}
