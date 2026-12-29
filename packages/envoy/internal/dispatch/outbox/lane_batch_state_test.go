package outbox

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

type laneStateBatch struct {
	items  []contracts.Envelope
	answer chan bus.BatchOutcome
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
	answers  []*laneStateAnswer
	plain    []contracts.Envelope
	singles  []*laneStateAnswer
	requests []*laneStateAnswer
	keeps    []*laneStateAnswer
	probing  chan struct{}
}

func (s *laneStateSender) slot() *laneStateAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot := &laneStateAnswer{answer: make(chan error, 1)}
	s.answers = append(s.answers, slot)
	if s.stopped {
		slot.given = true
		slot.answer <- bus.ErrWindowStopped
	}
	return slot
}

func (s *laneStateSender) giveLocked(slot *laneStateAnswer, err error) {
	if s.stopped || slot.given {
		return
	}
	slot.given = true
	slot.answer <- err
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
			slot.answer <- bus.ErrWindowStopped
		}
	}
}

func (s *laneStateSender) BatchRefusals(items []contracts.Envelope) ([]error, error) {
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

func (s *laneStateSender) PublishBatchAsync(_ context.Context, items []contracts.Envelope) bus.BatchSends {
	batch := laneStateBatch{items: slices.Clone(items), answer: make(chan bus.BatchOutcome, 1), slots: make([]*laneStateAnswer, len(items))}
	sends := bus.BatchSends{Answers: make([]<-chan error, len(items))}
	for i := range batch.slots {
		batch.slots[i] = s.slot()
		sends.Answers[i] = batch.slots[i].answer
	}
	outcome := make(chan bus.BatchOutcome, 1)
	sends.Outcome = outcome
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		ended := <-batch.answer
		s.mu.Lock()
		if s.stopped {
			ended = bus.BatchOutcome{Sent: ended.Sent, Err: bus.ErrWindowStopped, Gate: ended.Gate}
		}
		for i, slot := range batch.slots {
			if !slot.given {
				slot.given = true
				slot.answer <- bus.BatchItemAnswer(i, ended)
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

func (s *laneStateSender) Request(string, contracts.Envelope, bus.RequestOptions) <-chan error {
	slot := s.slot()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, slot)
	return slot.answer
}

func (s *laneStateSender) PublishStoredAsync(string, contracts.Envelope, string) <-chan error {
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
	return "notifications.dispatch.issue." + owner + ".message.created"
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
		sender := &laneStateSender{batches: make(chan laneStateBatch, 1)}
		c := laneStateChain("T-1")
		done := make(chan struct{})
		go func() {
			sendChains(ctx, Deps{LaneWindow: 200}, unfenced{}, uuid.Nil, sender, []*chain{c}, func(string) {})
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
		batch.answer <- bus.BatchOutcome{Sent: 3, Err: context.Canceled}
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
				sender := &laneStateSender{batches: make(chan laneStateBatch, 1)}
				c := laneStateChain("T-1")
				done := make(chan struct{})
				go func() {
					sendChains(ctx, Deps{LaneWindow: 200}, unfenced{}, uuid.Nil, sender, []*chain{c}, func(string) {})
					close(done)
				}()
				synctest.Wait()
				var batch laneStateBatch
				select {
				case batch = <-sender.batches:
				default:
					t.Fatal("the pass never opened the lane's batch")
				}
				stop(func() { batch.answer <- bus.BatchOutcome{Sent: 3, Stored: 2, Err: context.Canceled} })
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
		sender := &laneStateSender{batches: make(chan laneStateBatch, 1)}
		done := runChains(rig.deps, sender, []*chain{c})
		synctest.Wait()
		batch := <-sender.batches
		fake.Advance(time.Second)
		sender.cover(batch, 1)
		observed("the first event's answer", 1, 1)
		fake.Advance(time.Second)
		batch.answer <- bus.BatchOutcome{Sent: 3, Stored: 1, Err: bus.ErrBatchStopped}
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

func TestATaskWakeGoesAloneAsItsOwnEnvelope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wakes := make([]contracts.Envelope, 3)
		dests := make([]destination, len(wakes))
		for index := range wakes {
			wakes[index] = contracts.Envelope{
				EventID: fmt.Sprintf("T-1-%d", index), SourceEventID: fmt.Sprint(index + 1),
				DedupeKey: fmt.Sprintf("T-1-%d:dependency:T-9", index),
				Topic:     contracts.LegacyDispatchIssueSubject("T-9", report.TaskDependencyChangedEvent),
				Payload:   fmt.Sprintf(`{"id":%d,"issue_key":"T-9"}`, index+1),
			}
			dests[index] = destination{subject: wakes[index].Topic, id: "T-9", envelope: &wakes[index]}
		}
		sender := &laneStateSender{batches: make(chan laneStateBatch, 1)}
		done := runChains(Deps{}, sender, []*chain{laneStateChainOf("T-1", dests...)})
		want := []contracts.Envelope{wakes[0], standInEnvelope(wakes[0]), wakes[1], wakes[2]}
		for index := range want {
			synctest.Wait()
			if len(sender.batches) != 0 || len(sender.plain) != index+1 || !reflect.DeepEqual(sender.plain[index], want[index]) {
				t.Fatalf("send %d: the pass opened %d batches and sent %+v, want no batch and %+v last", index, len(sender.batches), sender.plain, want[index])
			}
			var answer error
			if index == 0 {
				answer = fmt.Errorf("%w: past the max payload", bus.ErrRefused)
			}
			sender.give(sender.singles[index], answer)
		}
		<-done
	})
}

func TestALaneBatchSettlesItsOwnerWithoutWaitingForAnotherOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &laneStateSender{batches: make(chan laneStateBatch, 2)}
		finished := make(chan string, 2)
		done := make(chan struct{})
		go func() {
			sendChains(context.Background(), Deps{}, unfenced{}, uuid.Nil, sender,
				[]*chain{laneStateChain("T-1"), laneStateChain("T-2")}, func(owner string) { finished <- owner })
			close(done)
		}()
		synctest.Wait()
		if len(sender.batches) != 2 {
			t.Fatalf("the pass opened %d batches, want one for each owner", len(sender.batches))
		}
		first, second := <-sender.batches, <-sender.batches
		second.answer <- bus.BatchOutcome{Sent: 3, Stored: 3}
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
		first.answer <- bus.BatchOutcome{Sent: 3, Stored: 3}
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

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestTheFastBatchWarningFollowsTheNewestGateRead(t *testing.T) {
	const (
		takesNone  = "dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time"
		takesAgain = "dispatch outbox: the stream takes fast batches again"
	)
	refusal := &bus.BatchStopError{Cause: bus.ErrStreamTakesNoBatch}
	type gateRead struct {
		window, lane int
		outcome      bus.BatchOutcome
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
				{1, 0, bus.BatchOutcome{Err: refusal, Gate: 2}},
				{0, 0, bus.BatchOutcome{Sent: 3, Stored: 3, Gate: 1}},
			},
			want: map[string]int{takesNone: 1, takesAgain: 0},
		},
		{
			name:  "a refusal with no gate read, and a refusal of a gate read older than the success before it",
			lanes: []int{1, 1, 1, 1},
			reads: []gateRead{
				{0, 0, bus.BatchOutcome{Err: refusal}},
				{1, 0, bus.BatchOutcome{Sent: 3, Stored: 3, Gate: 2}},
				{2, 0, bus.BatchOutcome{Err: refusal, Gate: 1}},
				{3, 0, bus.BatchOutcome{Sent: 3, Stored: 3, Gate: 3}},
			},
			want: map[string]int{takesNone: 0, takesAgain: 0},
		},
		{
			name:  "a refusal of a newer gate read after a success within one window",
			lanes: []int{2},
			reads: []gateRead{
				{0, 0, bus.BatchOutcome{Sent: 3, Stored: 3, Gate: 1}},
				{0, 1, bus.BatchOutcome{Err: refusal, Gate: 2}},
			},
			want: map[string]int{takesNone: 1, takesAgain: 0},
		},
		{
			name:  "a success of a newer gate read after a refusal within one window",
			lanes: []int{2},
			reads: []gateRead{
				{0, 0, bus.BatchOutcome{Err: refusal, Gate: 1}},
				{0, 1, bus.BatchOutcome{Sent: 3, Stored: 3, Gate: 2}},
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
					senders[window] = &laneStateSender{batches: make(chan laneStateBatch, lanes)}
					chains := make([]*chain, lanes)
					for lane := range chains {
						chains[lane] = laneStateChain(fmt.Sprintf("T-%d-%d", window+1, lane+1))
					}
					passes.Go(func() {
						sendChains(context.Background(), deps, unfenced{}, uuid.Nil, senders[window], chains, func(string) {})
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
