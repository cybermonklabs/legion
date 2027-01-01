package outbox

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type laneStateBatch struct {
	items  []contracts.Envelope
	answer chan envoybustest.BatchOutcome
	slots  []*laneStateAnswer
}

type laneStateAnswer struct {
	answer chan error
	given  bool
}

type laneStateSender struct {
	publishOnly
	batches      chan laneStateBatch
	itemRefusals []error
	refusal      error
	running      sync.WaitGroup

	mu       sync.Mutex
	stopped  bool
	opened   []chan envoybustest.BatchOutcome
	answers  []*laneStateAnswer
	plain    []contracts.Envelope
	singles  []*laneStateAnswer
	requests []*laneStateAnswer
	keeps    []*laneStateAnswer
	probing  chan struct{}
	clock    func() time.Time
	read     map[<-chan error]time.Time
}

func newLaneStateSender(t *testing.T, batches int) *laneStateSender {
	t.Helper()
	s := &laneStateSender{batches: make(chan laneStateBatch, batches)}
	t.Cleanup(func() {
		s.mu.Lock()
		opened := s.opened
		s.mu.Unlock()
		for _, answer := range opened {
			select {
			case answer <- envoybustest.BatchOutcome{Err: envoybustest.ErrWindowStopped}:
			default:
			}
		}
		s.Stop()
	})
	return s
}

func (s *laneStateSender) slot() *laneStateAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot := &laneStateAnswer{answer: make(chan error, 1)}
	s.answers = append(s.answers, slot)
	if s.stopped {
		slot.given = true
		slot.answer <- envoybustest.ErrWindowStopped
	}
	return slot
}

func (s *laneStateSender) giveLocked(slot *laneStateAnswer, err error) {
	if s.stopped || slot.given {
		return
	}
	s.answerLocked(slot, err)
}

func (s *laneStateSender) answerLocked(slot *laneStateAnswer, err error) {
	slot.given = true
	if err == nil && s.clock != nil {
		s.read[slot.answer] = s.clock()
	}
	slot.answer <- err
}

func (s *laneStateSender) AcknowledgedAt(answer <-chan error) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read[answer]
}

func (s *laneStateSender) give(slot *laneStateAnswer, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.giveLocked(slot, err)
}

func (s *laneStateSender) cover(batch laneStateBatch, covered int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, slot := range batch.slots[:covered] {
		s.giveLocked(slot, nil)
	}
}

func (s *laneStateSender) Stop() {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.running.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, slot := range s.answers {
		if !slot.given {
			slot.given = true
			slot.answer <- envoybustest.ErrWindowStopped
		}
	}
}

func (s *laneStateSender) BatchRefusals(items []envoybustest.BatchItem) ([]error, error) {
	if s.itemRefusals != nil {
		refusals := s.itemRefusals
		s.itemRefusals = nil
		return refusals, nil
	}
	if s.refusal != nil {
		return nil, s.refusal
	}
	return s.publishOnly.BatchRefusals(items)
}

func (s *laneStateSender) PublishBatchAsync(_ context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	batch := laneStateBatch{items: storedEnvelopes(items), answer: make(chan envoybustest.BatchOutcome, 1), slots: make([]*laneStateAnswer, len(items))}
	sends := envoybustest.BatchSends{Answers: make([]<-chan error, len(items))}
	for i := range batch.slots {
		batch.slots[i] = s.slot()
		sends.Answers[i] = batch.slots[i].answer
	}
	outcome := make(chan envoybustest.BatchOutcome, 1)
	sends.Outcome = outcome
	s.mu.Lock()
	s.opened = append(s.opened, batch.answer)
	s.mu.Unlock()
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		ended := <-batch.answer
		s.mu.Lock()
		if s.stopped {
			ended = envoybustest.BatchOutcome{Sent: ended.Sent, Err: envoybustest.ErrWindowStopped, Gate: ended.Gate}
		}
		for i, slot := range batch.slots {
			if !slot.given {
				s.answerLocked(slot, envoybustest.BatchItemAnswer(i, ended))
			}
		}
		s.mu.Unlock()
		outcome <- ended
	}()
	s.batches <- batch
	return sends
}

func (s *laneStateSender) PublishAsync(item contracts.Envelope) <-chan error {
	slot := s.slot()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plain = append(s.plain, item)
	s.singles = append(s.singles, slot)
	return slot.answer
}

func (s *laneStateSender) Request(string, contracts.Envelope, envoybustest.RequestOptions) <-chan error {
	slot := s.slot()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, slot)
	return slot.answer
}

func (s *laneStateSender) PublishStoredAsync(string, contracts.Envelope, string, *envoybustest.KeptCopyIdentity) <-chan error {
	slot := s.slot()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keeps = append(s.keeps, slot)
	return slot.answer
}

func (s *laneStateSender) Probe(time.Duration) error {
	if s.probing != nil {
		<-s.probing
	}
	return nil
}

func (s *laneStateSender) kept(t *testing.T, index int) *laneStateAnswer {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if index >= len(s.keeps) {
		t.Fatalf("the pass made %d keeps, want at least %d", len(s.keeps), index+1)
	}
	return s.keeps[index]
}

func (s *laneStateSender) single(t *testing.T, index int) *laneStateAnswer {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if index >= len(s.singles) {
		t.Fatalf("the pass made %d single publishes, want at least %d", len(s.singles), index+1)
	}
	return s.singles[index]
}

func (s *laneStateSender) answerSingles() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, slot := range s.singles {
		s.giveLocked(slot, nil)
	}
}

func (s *laneStateSender) request(t *testing.T, index int) *laneStateAnswer {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if index >= len(s.requests) {
		t.Fatalf("the pass made %d role forwards, want at least %d", len(s.requests), index+1)
	}
	return s.requests[index]
}

func (s *laneStateSender) requestTaken(index int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return index < len(s.requests) && s.requests[index].given && len(s.requests[index].answer) == 0
}

func laneStateTopic(owner string) string {
	return contracts.DispatchIssueSubject("TT", owner, "message.created")
}

func laneStateChainOf(owner string, dests ...destination) *chain {
	c := &chain{owner: owner}
	for index, dest := range dests {
		event := &batchEvent{
			pendingEvent: pendingEvent{owner: owner, due: true, event: model.Event{ID: int64(index + 1)}},
			item: contracts.Envelope{
				EventID: fmt.Sprintf("%s-%d", owner, index), SourceEventID: fmt.Sprint(index + 1),
				DedupeKey: fmt.Sprintf("%s-%d", owner, index), Topic: dest.subject, Payload: `{}`,
			},
		}
		send := &chainSend{event: event, dest: dest}
		event.sends = []*chainSend{send}
		c.sends = append(c.sends, send)
	}
	return c
}

func laneStateChain(owner string) *chain {
	topic := destination{subject: laneStateTopic(owner)}
	return laneStateChainOf(owner, topic, topic, topic)
}

func numberedFrom(first int64, c *chain) *chain {
	for index, send := range c.sends {
		send.event.event.ID = first + int64(index)
	}
	return c
}

func TestAStoppedPassDrainsItsLaneBatchBeforeReturning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sender := newLaneStateSender(t, 1)
		c := laneStateChain("T-1")
		done := make(chan struct{})
		go func() {
			sendChains(ctx, Deps{LaneWindow: 200}, unfenced{}, uuid.Nil, sender, []*chain{c}, func([]string) {})
			close(done)
		}()
		synctest.Wait()
		var batch laneStateBatch
		select {
		case batch = <-sender.batches:
		default:
			t.Fatal("the pass never opened the lane's batch")
		}
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the pass returned while its lane batch could still send")
		default:
		}
		batch.answer <- envoybustest.BatchOutcome{Sent: 3, Err: context.Canceled}
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("the pass did not return after draining the lane outcome")
		}
		if len(sender.plain) != 0 {
			t.Fatalf("the cancelled pass replayed %d sends", len(sender.plain))
		}
	})
}

type stoppingContext struct {
	context.Context
	stopped atomic.Bool
}

func (c *stoppingContext) Err() error {
	if c.stopped.Load() {
		return context.Canceled
	}
	return nil
}

func TestAStoppedPassRecordsEveryAnswerItsLaneBatchGives(t *testing.T) {
	for _, row := range []struct {
		name  string
		start func() (context.Context, func(answer func()))
		want  []sendState
		why   string
	}{
		{"the answer is in before the pass reads the stop", answeredBeforeTheStopIsRead,
			[]sendState{reached, reached, lost}, "the stream stored the first two of the batch before the stop"},
		{"the answer comes after the pass woke to the stop", answeredAfterThePassWokeToTheStop,
			[]sendState{lost, lost, lost}, "the bus read no acknowledgement of the batch before the stop, so every send of the run, each of which went out, is lost and released"},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := row.start()
				sender := newLaneStateSender(t, 1)
				c := laneStateChain("T-1")
				done := make(chan struct{})
				go func() {
					sendChains(ctx, Deps{LaneWindow: 200}, unfenced{}, uuid.Nil, sender, []*chain{c}, func([]string) {})
					close(done)
				}()
				synctest.Wait()
				var batch laneStateBatch
				select {
				case batch = <-sender.batches:
				default:
					t.Fatal("the pass never opened the lane's batch")
				}
				stop(func() { batch.answer <- envoybustest.BatchOutcome{Sent: 3, Stored: 2, Err: context.Canceled} })
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("the pass did not return after its lane batch answered")
				}
				for index, send := range c.sends {
					if send.state != row.want[index] {
						t.Errorf("send %d settled in state %d, want %d: %s", index, send.state, row.want[index], row.why)
					}
					if !send.sent() {
						t.Errorf("send %d does not count as sent, though the run went out as one batch", index)
					}
				}
				if len(sender.plain) != 0 || len(sender.batches) != 0 {
					t.Errorf("the stopped pass sent %d more publishes and %d more batches, want none", len(sender.plain), len(sender.batches))
				}
			})
		})
	}
}

func answeredBeforeTheStopIsRead() (context.Context, func(answer func())) {
	ctx := &stoppingContext{Context: context.Background()}
	return ctx, func(answer func()) {
		ctx.stopped.Store(true)
		answer()
	}
}

func answeredAfterThePassWokeToTheStop() (context.Context, func(answer func())) {
	ctx, cancel := context.WithCancel(context.Background())
	return ctx, func(answer func()) {
		cancel()
		synctest.Wait()
		answer()
	}
}

// Each event of a lane batch is timed from its own created_at to its own answer, and one that a
// stopped batch did not cover is timed once, when it is sent again and arrives.
func TestALaneBatchTimesEachEventOnceAlsoWhenItStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := clocktest.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC))
		rig := newTimedRig(fake)
		rig.deps.LaneWindow = 200
		c := laneStateChain("T-1")
		for index, send := range c.sends {
			send.event.item.IssuedAt = fake.Now().Add(-time.Duration(index) * 10 * time.Second).UnixMilli()
		}
		observed := func(after string, wantCount, wantSum float64) {
			t.Helper()
			synctest.Wait()
			if count, sum, _ := sendSeries(t, rig.registry, sendOwnerTopic, "1"); count != wantCount || sum != wantSum {
				t.Fatalf("after %s the topic sends are observed %v times summing %v s, want %v summing %v", after, count, sum, wantCount, wantSum)
			}
		}
		sender := newLaneStateSender(t, 1)
		done := runChains(rig.deps, sender, []*chain{c})
		synctest.Wait()
		batch := <-sender.batches
		fake.Advance(time.Second)
		sender.cover(batch, 1)
		observed("the first event's answer", 1, 1)
		fake.Advance(time.Second)
		batch.answer <- envoybustest.BatchOutcome{Sent: 3, Stored: 1, Err: envoybustest.ErrBatchStopped}
		observed("the batch's stop", 1, 1)
		fake.Advance(time.Second)
		sender.give(sender.singles[0], nil)
		observed("the second event's own send", 2, 1+13)
		fake.Advance(time.Second)
		sender.give(sender.singles[1], nil)
		observed("the third event's own send", 3, 1+13+24)
		<-done
	})
}

func laneStateWakes(count int) ([]contracts.Envelope, *chain) {
	wakes, dests := make([]contracts.Envelope, count), make([]destination, count)
	for index := range wakes {
		wakes[index] = contracts.Envelope{
			EventID: fmt.Sprintf("T-1-%d", index), SourceEventID: fmt.Sprint(index + 1),
			DedupeKey: fmt.Sprintf("T-1-%d:dependency:T-9", index),
			Topic:     contracts.DispatchIssueSubject("TT", "T-9", report.TaskDependencyChangedEvent),
			Payload:   fmt.Sprintf(`{"id":%d,"issue_key":"T-9"}`, index+1),
		}
		dests[index] = destination{subject: wakes[index].Topic, id: "T-9", envelope: &wakes[index]}
	}
	return wakes, laneStateChainOf("T-1", dests...)
}

func TestATaskWakeGoesOutAsItsOwnEnvelope(t *testing.T) {
	refused := fmt.Errorf("%w: past the max payload", envoybustest.ErrRefused)
	for _, row := range []struct {
		name string
		send func(t *testing.T, sender *laneStateSender, want []contracts.Envelope)
	}{
		{"in a run", func(t *testing.T, sender *laneStateSender, want []contracts.Envelope) {
			batch := <-sender.batches
			if len(sender.plain) != 0 || !reflect.DeepEqual(batch.items, want) {
				t.Fatalf("the pass sent %+v in a batch and %+v alone, want %+v in the batch", batch.items, sender.plain, want)
			}
			batch.answer <- envoybustest.BatchOutcome{Sent: len(want), Stored: len(want)}
		}},
		{"alone", func(t *testing.T, sender *laneStateSender, want []contracts.Envelope) {
			for index := range want {
				synctest.Wait()
				if len(sender.batches) != 0 || len(sender.plain) != index+1 || !reflect.DeepEqual(sender.plain[index], want[index]) {
					t.Fatalf("send %d: the pass opened %d batches and sent %+v, want no batch and %+v last", index, len(sender.batches), sender.plain, want[index])
				}
				var answer error
				if index == 0 && len(want) == 4 {
					answer = refused
				}
				sender.give(sender.singles[index], answer)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				wakes, c := laneStateWakes(3)
				rig := newTimedRig(clocktest.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)))
				sender := newLaneStateSender(t, 1)
				want := []contracts.Envelope{standInEnvelope(wakes[0]), wakes[1], wakes[2]}
				if row.name == "alone" {
					rig.deps.LaneWindow = 1
					want = append([]contracts.Envelope{wakes[0]}, want...)
				} else {
					sender.itemRefusals = []error{refused, nil, nil}
				}
				done := runChains(rig.deps, sender, []*chain{c})
				row.send(t, sender, want)
				<-done
				for kind, count := range map[string]float64{sendTaskDependency: 3, sendOwnerTopic: 0, sendSession: 0} {
					if got, _, _ := sendSeries(t, rig.registry, kind, "1"); got != count {
						t.Errorf("%v sends are timed as %s, want %v", got, kind, count)
					}
				}
			})
		})
	}
}

// A wake waits for the topic send of the event before it. The wakes whose topic sends are in go as a
// run, and the rest of a run that stopped goes again one at a time, none past an unanswered one.
func TestARunOfWakesHoldsOnlyThoseWhoseTopicSendsAreIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		topics := laneStateChainOf("T-1", slices.Repeat([]destination{{subject: laneStateTopic("T-1")}}, 8)...)
		_, wakes := laneStateWakes(8)
		for index, send := range wakes.sends[1:] {
			send.after = topics.sends[index]
		}
		sender := newLaneStateSender(t, 2)
		done := runChains(Deps{}, sender, []*chain{topics, wakes})
		var sent []string
		alone := func(after string, more ...string) {
			t.Helper()
			synctest.Wait()
			sent = append(sent, more...)
			var got []string
			for _, item := range sender.plain {
				kind := "topic "
				if item.Topic == wakes.sends[0].dest.subject {
					kind = "wake "
				}
				got = append(got, kind+item.SourceEventID)
			}
			if !slices.Equal(got, sent) {
				t.Fatalf("after %s the sends made alone are %q, want %q", after, got, sent)
			}
		}
		answer := func(index int) { sender.give(sender.single(t, index), nil) }

		alone("the pass's start", "wake 1")
		topicRun := <-sender.batches
		sender.cover(topicRun, 5)
		alone("five topic answers")
		answer(0)
		alone("the first wake's answer")
		if len(sender.batches) != 1 {
			t.Fatalf("with five topic sends in, the wakes behind them opened %d batches, want one", len(sender.batches))
		}
		wakeRun := <-sender.batches
		if len(topicRun.items) != 8 || len(wakeRun.items) != 5 || wakeRun.items[0].SourceEventID != "2" {
			t.Fatalf("the topic's run holds %d sends and the wakes' %+v, want 8 and wakes 2 to 6", len(topicRun.items), wakeRun.items)
		}
		topicRun.answer <- envoybustest.BatchOutcome{Sent: 8, Stored: 5, Err: envoybustest.ErrBatchStopped}
		alone("the topic run's stop", "topic 6")
		wakeRun.answer <- envoybustest.BatchOutcome{Sent: 5, Stored: 1, Err: envoybustest.ErrBatchStopped}
		alone("the wakes' stop", "wake 3")
		answer(2)
		alone("wake 3's answer", "wake 4")
		answer(3)
		alone("wake 4's answer", "wake 5")
		answer(4)
		alone("wake 5's answer", "wake 6")
		answer(5)
		alone("wake 6's answer, with topic 6 still open")
		answer(1)
		alone("topic 6's answer", "topic 7", "wake 7")
		answer(7)
		alone("wake 7's answer, with topic 7 still open")
		answer(6)
		alone("topic 7's answer", "topic 8", "wake 8")
		answer(8)
		answer(9)
		<-done
		if len(sender.batches) != 0 {
			t.Fatalf("the rest of the stopped runs opened %d more batches, want none", len(sender.batches))
		}
	})
}

func TestALaneRunEndsBeforeASendThatGoesAlone(t *testing.T) {
	t.Parallel()
	reader := contracts.LegacyAgentSubject("lane-reader")
	otherForm, err := native.DispatchAgentSubject("TT", "lane-reader")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		make func(send *chainSend)
		want int
	}{
		{"a plain copy", func(*chainSend) {}, 6},
		{"a copy whose topic send is in", func(send *chainSend) { send.after = &chainSend{state: reached} }, 6},
		{"a copy whose topic send was refused for good", func(send *chainSend) { send.after = &chainSend{state: refused} }, 6},
		{"a copy whose topic send has no answer", func(send *chainSend) { send.after = &chainSend{} }, 3},
		{"a copy of an event that may have been sent", func(send *chainSend) { send.event.mayBeSent = true }, 3},
		{"a role forward to the same session", func(send *chainSend) {
			send.dest = destination{subject: contracts.RoleTopicPrefix + "reviewer", role: "reviewer", forward: &roleForward{holder: "lane-reader"}}
		}, 3},
		{"a delivery intent", func(send *chainSend) { send.dest.intent = &model.DeliveryIntent{} }, 3},
		{"a copy decided behind a mention", func(send *chainSend) { send.dest.postIntentComment = "comment" }, 3},
		{"a copy that nobody could judge", func(send *chainSend) { send.dest.unjudged = errors.New("no answer") }, 3},
		{"a copy on another form of the session's name", func(send *chainSend) { send.dest.subject = otherForm }, 6},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := laneStateChainOf("T-1", slices.Repeat([]destination{{subject: reader}}, 6)...)
			row.make(c.sends[3])
			if got := len(laneRun(c, 200)); got != row.want {
				t.Fatalf("the run holds %d sends with %s in the 4th place, want %d", got, row.name, row.want)
			}
		})
	}
}

func TestALaneBatchSettlesItsOwnerWithoutWaitingForAnotherOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := newLaneStateSender(t, 2)
		finished := make(chan string, 2)
		done := make(chan struct{})
		go func() {
			sendChains(context.Background(), Deps{}, unfenced{}, uuid.Nil, sender,
				[]*chain{laneStateChain("T-1"), laneStateChain("T-2")}, func(owners []string) {
					for _, owner := range owners {
						finished <- owner
					}
				})
			close(done)
		}()
		synctest.Wait()
		if len(sender.batches) != 2 {
			t.Fatalf("the pass opened %d batches, want one for each owner", len(sender.batches))
		}
		first, second := <-sender.batches, <-sender.batches
		second.answer <- envoybustest.BatchOutcome{Sent: 3, Stored: 3}
		synctest.Wait()
		select {
		case owner := <-finished:
			if owner != "T-2" {
				t.Fatalf("settled %s before its answers, want only T-2", owner)
			}
		default:
			t.Fatal("T-2's answered batch waited for T-1's unacknowledged batch")
		}
		select {
		case owner := <-finished:
			t.Fatalf("also settled %s while T-1 still had no answer", owner)
		default:
		}
		first.answer <- envoybustest.BatchOutcome{Sent: 3, Stored: 3}
		synctest.Wait()
		if owner := <-finished; owner != "T-1" {
			t.Fatalf("the remaining settled owner is %s, want T-1", owner)
		}
		select {
		case <-done:
		default:
			t.Fatal("the pass did not return after both owners settled")
		}
	})
}

// TestAnEventWhoseFirstCopyWaitsOnAMentionIsNotHeldByItself puts two copies of one event on one
// chain, the first of which waits on a mention. The second is held behind it, and the event must
// wait for the mention's delay: an event that counts as its own blocker is released, with no time at
// which it is looked at again.
func TestAnEventWhoseFirstCopyWaitsOnAMentionIsNotHeldByItself(t *testing.T) {
	t.Parallel()
	subject := contracts.LegacyAgentSubject("ses-mentioned")
	c := laneStateChainOf("T-1",
		destination{subject: subject, intent: &model.DeliveryIntent{ID: "waiting"}}, destination{subject: subject})
	event, second := c.sends[0].event, c.sends[1]
	second.event, event.sends = event, c.sends
	deps := Deps{Intents: func(context.Context, model.DeliveryIntent, *model.SendTurn, model.Fence) (model.IntentOutcome, error) {
		return model.IntentOutcome{LeftToLaterRelease: true, Unsent: true}, nil
	}}

	sendChains(t.Context(), deps, unfenced{}, uuid.Nil, &laneStateSender{}, []*chain{c}, func([]string) {})

	if second.state != held || second.heldBy != event {
		t.Fatalf("setup: the second copy settled in state %d, want it held by its own event's first copy", second.state)
	}
	if settled := deps.settleEvent(event, false); settled.state != blocked || settled.delay == nil || *settled.delay != mentionPendingDelay {
		t.Fatalf("the event settled %+v, want it blocked for the mention's delay, %s", settled, mentionPendingDelay)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestTheFastBatchWarningFollowsTheNewestGateRead(t *testing.T) {
	const (
		takesNone  = "dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time"
		takesAgain = "dispatch outbox: the stream takes fast batches again"
	)
	refusal := &envoybustest.BatchStopError{Cause: envoybustest.ErrStreamTakesNoBatch}
	type gateRead struct {
		window, lane int
		outcome      envoybustest.BatchOutcome
	}
	for _, row := range []struct {
		name  string
		lanes []int
		reads []gateRead
		want  map[string]int
	}{
		{
			name:  "an earlier window's success read after a later window's refusal",
			lanes: []int{1, 1},
			reads: []gateRead{
				{1, 0, envoybustest.BatchOutcome{Err: refusal, Gate: 2}},
				{0, 0, envoybustest.BatchOutcome{Sent: 3, Stored: 3, Gate: 1}},
			},
			want: map[string]int{takesNone: 1, takesAgain: 0},
		},
		{
			name:  "a refusal with no gate read, and a refusal of a gate read older than the success before it",
			lanes: []int{1, 1, 1, 1},
			reads: []gateRead{
				{0, 0, envoybustest.BatchOutcome{Err: refusal}},
				{1, 0, envoybustest.BatchOutcome{Sent: 3, Stored: 3, Gate: 2}},
				{2, 0, envoybustest.BatchOutcome{Err: refusal, Gate: 1}},
				{3, 0, envoybustest.BatchOutcome{Sent: 3, Stored: 3, Gate: 3}},
			},
			want: map[string]int{takesNone: 0, takesAgain: 0},
		},
		{
			name:  "a refusal of a newer gate read after a success within one window",
			lanes: []int{2},
			reads: []gateRead{
				{0, 0, envoybustest.BatchOutcome{Sent: 3, Stored: 3, Gate: 1}},
				{0, 1, envoybustest.BatchOutcome{Err: refusal, Gate: 2}},
			},
			want: map[string]int{takesNone: 1, takesAgain: 0},
		},
		{
			name:  "a success of a newer gate read after a refusal within one window",
			lanes: []int{2},
			reads: []gateRead{
				{0, 0, envoybustest.BatchOutcome{Err: refusal, Gate: 1}},
				{0, 1, envoybustest.BatchOutcome{Sent: 3, Stored: 3, Gate: 2}},
			},
			want: map[string]int{takesNone: 1, takesAgain: 1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logs logtest.Recorder
			logtest.SetDefault(t, &logs)
			synctest.Test(t, func(t *testing.T) {
				deps := New(Deps{LaneWindow: 200}).deps
				senders := make([]*laneStateSender, len(row.lanes))
				batches := make([][]laneStateBatch, len(row.lanes))
				var passes sync.WaitGroup
				for window, lanes := range row.lanes {
					senders[window] = newLaneStateSender(t, lanes)
					chains := make([]*chain, lanes)
					for lane := range chains {
						chains[lane] = laneStateChain(fmt.Sprintf("T-%d-%d", window+1, lane+1))
					}
					passes.Go(func() {
						sendChains(context.Background(), deps, unfenced{}, uuid.Nil, senders[window], chains, func([]string) {})
					})
					synctest.Wait()
					for range lanes {
						batches[window] = append(batches[window], <-senders[window].batches)
					}
				}
				for _, read := range row.reads {
					batches[read.window][read.lane].answer <- read.outcome
					if read.outcome.Err != nil {
						for range 3 {
							synctest.Wait()
							senders[read.window].answerSingles()
						}
					}
					synctest.Wait()
				}
				passes.Wait()
				got := map[string]int{}
				for _, record := range logs.Records() {
					got[record.Message]++
				}
				for message, count := range row.want {
					if got[message] != count {
						t.Errorf("logged %q %d times, want %d", message, got[message], count)
					}
				}
			})
		})
	}
}
