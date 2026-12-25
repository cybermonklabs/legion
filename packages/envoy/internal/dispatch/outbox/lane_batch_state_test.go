package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

type laneStateBatch struct {
	items  []bus.BatchItem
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

func (s *laneStateSender) BatchRefusals(items []bus.BatchItem) ([]error, error) {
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

func (s *laneStateSender) PublishBatchAsync(_ context.Context, items []bus.BatchItem) bus.BatchSends {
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

type stoppedPass struct {
	sender            *laneStateSender
	relays            map[string]chan error
	failsBeforeTurn   map[string]error
	heldByAnother     map[string]bool
	taken             []laneStateBatch
	handOn            chan struct{}
	handOnce          sync.Once
	reads             atomic.Int32
	parks             atomic.Int32
	parkedAfterAnswer atomic.Bool
}

func (p *stoppedPass) now() time.Time {
	if p.reads.Add(1) > 1 {
		if p.parks.Add(1) == 1 {
			p.parkedAfterAnswer.Store(p.sender.requestTaken(0))
		}
		<-p.handOn
	}
	return time.Now()
}

func (p *stoppedPass) handForwardOn() {
	p.handOnce.Do(func() { close(p.handOn) })
}

func (p *stoppedPass) batch(t *testing.T, index int) laneStateBatch {
	t.Helper()
	for drained := false; !drained; {
		select {
		case batch := <-p.sender.batches:
			p.taken = append(p.taken, batch)
		default:
			drained = true
		}
	}
	if index >= len(p.taken) {
		t.Fatalf("the pass opened %d batches, want at least %d", len(p.taken), index+1)
	}
	return p.taken[index]
}

func (p *stoppedPass) relay(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, _ model.Fence) (model.IntentOutcome, error) {
	if err := p.failsBeforeTurn[intent.ID]; err != nil {
		return model.IntentOutcome{}, err
	}
	if p.heldByAnother[intent.ID] {
		return model.IntentOutcome{}, nil
	}
	if err := turn.Await(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	turn.Release(true)
	if err := <-p.relays[intent.ID]; err != nil {
		return model.IntentOutcome{}, err
	}
	return model.IntentOutcome{Settled: true}, nil
}

func (p *stoppedPass) relayChain(owner string, ids ...string) *chain {
	dests := make([]destination, len(ids))
	for index, id := range ids {
		p.relays[id] = make(chan error, 1)
		dests[index] = destination{subject: contracts.LegacyAgentSubject("ses-relayed"), intent: &model.DeliveryIntent{ID: id}}
	}
	return laneStateChainOf(owner, dests...)
}

func laneStateSingle(owner string) *chain {
	return laneStateChainOf(owner, destination{subject: laneStateTopic(owner)})
}

func laneStateForward(owner string) *chain {
	return laneStateChainOf(owner, destination{
		subject: "notifications.role.reviewer", label: "role", id: "reviewer", role: "reviewer",
		forward: &roleForward{holder: "ses-holder", resolvedAt: time.Now()},
	})
}

func TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop(t *testing.T) {
	batchStopped := &bus.BatchStopError{Cause: errors.New("the stream denied the batch's second message")}
	timedOut := fmt.Errorf("%w: the acknowledgement timed out", bus.ErrNotAcknowledged)
	pastDeadline := fmt.Errorf("%w: the hold's deadline passed before the batch's first message", bus.ErrWindowDeadline)
	refused := fmt.Errorf("%w: past the max payload", bus.ErrRefused)
	pinFailed := fmt.Errorf("%w: the window's pin found no connection", bus.ErrUnavailable)
	connectionLost := fmt.Errorf("%w: the connection closed under the batch", bus.ErrUnavailable)
	notConnected := fmt.Errorf("%w: nats: connection closed", bus.ErrUnavailable)
	unsentFor := func(cause error) error { return fmt.Errorf("%w: %w", bus.ErrUnsent, cause) }
	failedRead := fmt.Errorf("%w: load the attempt: the database refused the read", model.ErrRelayUnsent)
	end := func(index int, outcome bus.BatchOutcome) func(*testing.T, *stoppedPass) {
		return func(t *testing.T, p *stoppedPass) { p.batch(t, index).answer <- outcome }
	}
	for _, row := range []struct {
		name          string
		chains        func(p *stoppedPass) []*chain
		itemRefusals  []error
		refusal       error
		pausesForward bool
		before        func(t *testing.T, p *stoppedPass)
		holds         bool
		after         func(t *testing.T, p *stoppedPass)
		want          [][]sendState
		singles       int
		counted       []string
		sent          []int64
		check         func(t *testing.T, p *stoppedPass, chains []*chain)
	}{
		{
			name:    "a run's covered sends answered before the stop (B5)",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1"), laneStateSingle("T-2")} },
			before:  end(0, bus.BatchOutcome{Sent: 3, Stored: 3}),
			want:    [][]sendState{{reached, reached, reached}, {lost}},
			singles: 1,
		},
		{
			name:   "a run's covered sends answered after the stop",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			holds:  true,
			after:  end(0, bus.BatchOutcome{Sent: 3, Stored: 3}),
			want:   [][]sendState{{lost, lost, lost}},
			sent:   []int64{1, 2, 3},
		},
		{
			name:   "a run the stop ended before it handed off any send",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			holds:  true,
			after:  end(0, bus.BatchOutcome{Sent: 0}),
			want:   [][]sendState{{unsent, unsent, unsent}},
			sent:   []int64{},
		},
		{
			name:   "a run the stop ended once it handed off its first send",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			holds:  true,
			after:  end(0, bus.BatchOutcome{Sent: 1}),
			want:   [][]sendState{{lost, unsent, unsent}},
			sent:   []int64{1},
		},
		{
			name:   "a run the stop ended once it handed off every send",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			holds:  true,
			after:  end(0, bus.BatchOutcome{Sent: 3}),
			want:   [][]sendState{{lost, lost, lost}},
			sent:   []int64{1, 2, 3},
		},
		{
			name: "a run the reply path's fence refused before its first write",
			chains: func(*stoppedPass) []*chain {
				return []*chain{laneStateChain("T-1"), numberedFrom(11, laneStateChainOf("T-2", destination{subject: laneStateTopic("T-2")}, destination{subject: laneStateTopic("T-2")}))}
			},
			before: func(t *testing.T, p *stoppedPass) {
				p.batch(t, 0).answer <- bus.BatchOutcome{Sent: 0, Err: bus.ErrReplyPathShut}
				synctest.Wait()
				p.sender.give(p.sender.single(t, 0), nil)
			},
			want:    [][]sendState{{unsent, unsent, unsent}, {reached, unsent}},
			singles: 1,
			sent:    []int64{11},
			check: func(t *testing.T, _ *stoppedPass, chains []*chain) {
				if !chains[0].sends[0].connection {
					t.Error("the run's first send does not carry the connection fact, though its batch met the reply path's shut fence")
				}
			},
		},
		{
			name: "a run the hold's deadline refused before its first write",
			chains: func(*stoppedPass) []*chain {
				return []*chain{laneStateChain("T-1"), numberedFrom(11, laneStateChainOf("T-2", destination{subject: laneStateTopic("T-2")}, destination{subject: laneStateTopic("T-2")}))}
			},
			before: func(t *testing.T, p *stoppedPass) {
				p.batch(t, 0).answer <- bus.BatchOutcome{Sent: 0, Err: pastDeadline}
				synctest.Wait()
				p.sender.give(p.sender.single(t, 0), nil)
			},
			want:    [][]sendState{{unsent, unsent, unsent}, {reached, unsent}},
			singles: 1,
			sent:    []int64{11},
			check: func(t *testing.T, _ *stoppedPass, chains []*chain) {
				if !chains[0].sends[0].fenced {
					t.Error("the run's first send is not fenced, though the hold's deadline refused its batch")
				}
			},
		},
		{
			name: "a single publish the reply path's fence refused before its write",
			chains: func(*stoppedPass) []*chain {
				return []*chain{laneStateSingle("T-1"), numberedFrom(11, laneStateChainOf("T-2", destination{subject: laneStateTopic("T-2")}, destination{subject: laneStateTopic("T-2")}))}
			},
			before: func(t *testing.T, p *stoppedPass) {
				p.sender.give(p.sender.single(t, 0), unsentFor(bus.ErrReplyPathShut))
				synctest.Wait()
				p.sender.give(p.sender.single(t, 1), nil)
			},
			want:    [][]sendState{{unsent}, {reached, unsent}},
			singles: 2,
			sent:    []int64{11},
			check: func(t *testing.T, _ *stoppedPass, chains []*chain) {
				if !chains[0].sends[0].connection {
					t.Error("the refused publish does not carry the connection fact, though the reply path's fence was shut")
				}
			},
		},
		{
			name: "a single publish refused before its write on a connection that was not connected",
			chains: func(*stoppedPass) []*chain {
				return []*chain{laneStateSingle("T-1"), numberedFrom(11, laneStateChainOf("T-2", destination{subject: laneStateTopic("T-2")}, destination{subject: laneStateTopic("T-2")}))}
			},
			before: func(t *testing.T, p *stoppedPass) {
				p.sender.give(p.sender.single(t, 0), unsentFor(notConnected))
				synctest.Wait()
				p.sender.give(p.sender.single(t, 1), nil)
			},
			want:    [][]sendState{{unsent}, {reached, unsent}},
			singles: 2,
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{11},
			check: func(t *testing.T, _ *stoppedPass, chains []*chain) {
				if !chains[0].sends[0].connection {
					t.Error("the refused publish does not carry the connection fact, though NATS was not connected")
				}
			},
		},
		{
			name:    "a run whose commit the bus never handed off, the connection closing under it",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, bus.BatchOutcome{Sent: 2, Err: connectionLost}),
			want:    [][]sendState{{lost, lost, unsent}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1, 2},
		},
		{
			name:    "a run the connection was lost under before its first write",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, bus.BatchOutcome{Sent: 0, Err: connectionLost}),
			want:    [][]sendState{{unsent, unsent, unsent}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{},
			check: func(t *testing.T, _ *stoppedPass, chains []*chain) {
				if !chains[0].sends[0].connection {
					t.Error("the run's first send does not carry the connection fact, though its batch met a lost connection")
				}
			},
		},
		{
			name:   "a run's sends the bus read the acknowledgement of before the stop, its batch ending after (B5b)",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before: func(t *testing.T, p *stoppedPass) { p.sender.cover(p.batch(t, 0), 2) },
			holds:  true,
			after:  end(0, bus.BatchOutcome{Sent: 3, Stored: 3}),
			want:   [][]sendState{{reached, reached, lost}},
		},
		{
			name:    "a run's uncovered send answered before the stop goes alone (B7)",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, bus.BatchOutcome{Sent: 3, Stored: 1, Err: batchStopped}),
			after:   func(t *testing.T, p *stoppedPass) { p.sender.give(p.sender.single(t, 0), nil) },
			want:    [][]sendState{{reached, lost, lost}},
			singles: 1,
			sent:    []int64{1, 2, 3},
			check: func(t *testing.T, p *stoppedPass, _ []*chain) {
				if got := p.sender.plain[0].SourceEventID; got != "2" {
					t.Errorf("the send that went alone is of event %s, want the first the batch did not cover, 2", got)
				}
			},
		},
		{
			name:    "a run's uncovered send goes alone before the stop, and the batch never handed off the send after it",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, bus.BatchOutcome{Sent: 2, Stored: 1, Err: batchStopped}),
			want:    [][]sendState{{reached, lost, unsent}},
			singles: 1,
			sent:    []int64{1, 2},
		},
		{
			name: "a run's uncovered sends the batch handed off, the pass stopped by a lost connection before they go alone",
			chains: func(*stoppedPass) []*chain {
				return []*chain{numberedFrom(11, laneStateSingle("T-2")), laneStateChain("T-1")}
			},
			before: func(t *testing.T, p *stoppedPass) {
				p.sender.give(p.sender.single(t, 0), connectionLost)
				synctest.Wait()
				p.batch(t, 0).answer <- bus.BatchOutcome{Sent: 3, Stored: 1, Err: batchStopped}
			},
			want:    [][]sendState{{lost}, {reached, lost, lost}},
			singles: 1,
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1, 2, 3, 11},
		},
		{
			name: "a run's uncovered sends the batch never handed off, the pass stopped by a lost connection before they go alone",
			chains: func(*stoppedPass) []*chain {
				return []*chain{numberedFrom(11, laneStateSingle("T-2")), laneStateChain("T-1")}
			},
			before: func(t *testing.T, p *stoppedPass) {
				p.sender.give(p.sender.single(t, 0), connectionLost)
				synctest.Wait()
				p.batch(t, 0).answer <- bus.BatchOutcome{Sent: 1, Stored: 1, Err: batchStopped}
			},
			want:    [][]sendState{{lost}, {reached, unsent, unsent}},
			singles: 1,
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1, 11},
		},
		{
			name:   "a run's uncovered send answered after the stop",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before: func(t *testing.T, p *stoppedPass) { p.sender.cover(p.batch(t, 0), 1) },
			holds:  true,
			after:  end(0, bus.BatchOutcome{Sent: 3, Stored: 1, Err: batchStopped}),
			want:   [][]sendState{{reached, lost, lost}},
		},
		{
			name:    "a run's send held behind a send of its batch that failed, the batch having handed it off",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, bus.BatchOutcome{Sent: 3, Stored: 1, Err: timedOut}),
			want:    [][]sendState{{reached, failed, held}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1, 2, 3},
		},
		{
			name:    "a run's send held behind a send of its batch that failed, the batch never having handed it off",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, bus.BatchOutcome{Sent: 2, Stored: 1, Err: timedOut}),
			want:    [][]sendState{{reached, failed, held}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1, 2},
		},
		{
			name:    "a run's sends behind a send that met a lost connection before the stop",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1"), laneStateSingle("T-2")} },
			before:  end(0, bus.BatchOutcome{Sent: 3, Err: connectionLost}),
			want:    [][]sendState{{lost, lost, lost}, {lost}},
			singles: 1,
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
		},
		{
			name:    "a single publish answered before the stop",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateSingle("T-1"), laneStateSingle("T-2")} },
			before:  func(t *testing.T, p *stoppedPass) { p.sender.give(p.sender.single(t, 0), nil) },
			want:    [][]sendState{{reached}, {lost}},
			singles: 2,
		},
		{
			name:   "a single publish timing out after the stop while a batch runs (C3)",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1"), laneStateSingle("T-2")} },
			holds:  true,
			after: func(t *testing.T, p *stoppedPass) {
				p.sender.give(p.sender.single(t, 0), timedOut)
				synctest.Wait()
				p.batch(t, 0).answer <- bus.BatchOutcome{Sent: 3, Stored: 3}
			},
			want:    [][]sendState{{lost, lost, lost}, {lost}},
			singles: 1,
		},
		{
			name:    "a role forward answered before the stop",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateForward("T-1"), laneStateSingle("T-2")} },
			before:  func(t *testing.T, p *stoppedPass) { p.sender.give(p.sender.request(t, 0), nil) },
			want:    [][]sendState{{reached}, {lost}},
			singles: 1,
		},
		{
			name:          "a role forward the window answered before the stop, its wrapper handing the answer on after it",
			chains:        func(*stoppedPass) []*chain { return []*chain{laneStateForward("T-1")} },
			pausesForward: true,
			before:        func(t *testing.T, p *stoppedPass) { p.sender.give(p.sender.request(t, 0), nil) },
			holds:         true,
			after:         func(_ *testing.T, p *stoppedPass) { p.handForwardOn() },
			want:          [][]sendState{{reached}},
			check: func(t *testing.T, p *stoppedPass, _ []*chain) {
				if p.parks.Load() == 0 || !p.parkedAfterAnswer.Load() {
					t.Errorf("the forward's wrapper parked %d times on the clock, the first after taking the window's answer: %t; want its parked read to be the one after the answer",
						p.parks.Load(), p.parkedAfterAnswer.Load())
				}
			},
		},
		{
			name:   "a role forward answered after the stop while a batch runs",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1"), laneStateForward("T-2")} },
			holds:  true,
			after: func(t *testing.T, p *stoppedPass) {
				p.sender.give(p.sender.request(t, 0), nil)
				synctest.Wait()
				p.batch(t, 0).answer <- bus.BatchOutcome{Sent: 3, Stored: 3}
			},
			want: [][]sendState{{lost, lost, lost}, {lost}},
		},
		{
			name: "a relay launched ahead answered before the stop",
			chains: func(p *stoppedPass) []*chain {
				return []*chain{p.relayChain("T-1", "first", "second"), laneStateSingle("T-2")}
			},
			before: func(_ *testing.T, p *stoppedPass) {
				close(p.relays["first"])
				close(p.relays["second"])
			},
			want:    [][]sendState{{reached, reached}, {lost}},
			singles: 1,
		},
		{
			name:   "a relay launched ahead answered after the stop",
			chains: func(p *stoppedPass) []*chain { return []*chain{p.relayChain("T-1", "first", "second")} },
			before: func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			holds:  true,
			after:  func(_ *testing.T, p *stoppedPass) { close(p.relays["second"]) },
			want:   [][]sendState{{reached, lost}},
		},
		{
			name:   "a relay launched ahead answered before the stop, behind one that had not",
			chains: func(p *stoppedPass) []*chain { return []*chain{p.relayChain("T-1", "first", "second")} },
			before: func(_ *testing.T, p *stoppedPass) { close(p.relays["second"]) },
			after:  func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			want:   [][]sendState{{lost, reached}},
			check: func(t *testing.T, _ *stoppedPass, chains []*chain) {
				second := chains[0].sends[1]
				if settled := (Deps{}).settleEvent(second.event, false); settled.state != published || !slices.Equal(settled.reached, []string{second.dest.subject}) {
					t.Errorf("the second relay's event settled %s with %v reached, want it published with its intent's destination", settled.state, settled.reached)
				}
			},
		},
		{
			name: "a relay launched ahead answered before the stop, behind one that failed its settle and one that had not answered",
			chains: func(p *stoppedPass) []*chain {
				return []*chain{p.relayChain("T-1", "first", "second", "third")}
			},
			before: func(_ *testing.T, p *stoppedPass) {
				p.relays["second"] <- errors.New("settle the intent: the database refused the write")
				close(p.relays["third"])
			},
			after: func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			want:  [][]sendState{{lost, lost, reached}},
			sent:  []int64{1, 2, 3},
			check: func(t *testing.T, _ *stoppedPass, chains []*chain) {
				third := chains[0].sends[2]
				if settled := (Deps{}).settleEvent(third.event, false); settled.state != published || !slices.Equal(settled.reached, []string{third.dest.subject}) {
					t.Errorf("the third relay's event settled %s with %v reached, want it published with its intent's destination", settled.state, settled.reached)
				}
			},
		},
		{
			name: "a relay launched ahead that failed its first read before its turn, behind one that had not answered",
			chains: func(p *stoppedPass) []*chain {
				p.failsBeforeTurn = map[string]error{"second": failedRead}
				return []*chain{p.relayChain("T-1", "first", "second")}
			},
			after: func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			want:  [][]sendState{{lost, unsent}},
			sent:  []int64{1},
		},
		{
			name: "a relay launched ahead whose attempt another sender holds, behind one that had not answered",
			chains: func(p *stoppedPass) []*chain {
				p.heldByAnother = map[string]bool{"second": true}
				return []*chain{p.relayChain("T-1", "first", "second")}
			},
			after: func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			want:  [][]sendState{{lost, unsent}},
			sent:  []int64{1},
		},
		{
			name: "a relay that failed its first read before its turn, with no loss before it",
			chains: func(p *stoppedPass) []*chain {
				p.failsBeforeTurn = map[string]error{"first": failedRead}
				return []*chain{p.relayChain("T-1", "first")}
			},
			want:    [][]sendState{{failed}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
		},
		{
			name:    "a window refusal at the run's preflight, the pin finding no connection",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			refusal: unsentFor(pinFailed),
			want:    [][]sendState{{unsent, unsent, unsent}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{},
			check: func(t *testing.T, p *stoppedPass, chains []*chain) {
				if len(p.sender.batches) != 0 || !chains[0].sends[0].connection {
					t.Errorf("the refused run opened %d batches and its first send's connection fact is %t, want none and true",
						len(p.sender.batches), chains[0].sends[0].connection)
				}
			},
		},
		{
			name:    "a window refusal at the run's preflight, the reply path's fence shut",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			refusal: unsentFor(bus.ErrReplyPathShut),
			want:    [][]sendState{{unsent, unsent, unsent}},
			sent:    []int64{},
			check: func(t *testing.T, p *stoppedPass, chains []*chain) {
				if len(p.sender.batches) != 0 || !chains[0].sends[0].connection {
					t.Errorf("the refused run opened %d batches and its first send's connection fact is %t, want none and true",
						len(p.sender.batches), chains[0].sends[0].connection)
				}
			},
		},
		{
			name:         "a window refusal at the preflight of a run's stand-in, the pin finding no connection",
			chains:       func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			itemRefusals: []error{nil, refused, nil},
			refusal:      unsentFor(pinFailed),
			want:         [][]sendState{{unsent, unsent, unsent}},
			counted: []string{
				`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`,
				`envoy_dispatch_outbox_publish_failures_total{reason="refused"} 1`,
			},
			sent: []int64{},
			check: func(t *testing.T, p *stoppedPass, chains []*chain) {
				if len(p.sender.batches) != 0 || chains[0].sends[1].standIn == nil {
					t.Errorf("the refused run opened %d batches and its refused send's stand-in is %v, want none and made",
						len(p.sender.batches), chains[0].sends[1].standIn)
				}
			},
		},
		{
			name:    "a refusal answered before the stop sends its stand-in",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateSingle("T-1"), laneStateSingle("T-2")} },
			before:  func(t *testing.T, p *stoppedPass) { p.sender.give(p.sender.single(t, 0), refused) },
			after:   func(t *testing.T, p *stoppedPass) { p.sender.give(p.sender.single(t, 2), nil) },
			want:    [][]sendState{{lost}, {lost}},
			singles: 3,
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="refused"} 1`},
			check: func(t *testing.T, p *stoppedPass, _ []*chain) {
				if standIn := p.sender.plain[2]; standIn.SourceEventID != "1" || !strings.Contains(standIn.Payload, `"payload_omitted":true`) {
					t.Errorf("the third single publish is %+v, want the refused event's stand-in", standIn)
				}
			},
		},
		{
			name:   "a refusal answered after the stop while a batch runs",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1"), laneStateSingle("T-2")} },
			holds:  true,
			after: func(t *testing.T, p *stoppedPass) {
				p.sender.give(p.sender.single(t, 0), refused)
				synctest.Wait()
				p.batch(t, 0).answer <- bus.BatchOutcome{Sent: 3, Stored: 3}
			},
			want:    [][]sendState{{lost, lost, lost}, {lost}},
			singles: 1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				p := &stoppedPass{
					sender: &laneStateSender{batches: make(chan laneStateBatch, 2), itemRefusals: row.itemRefusals, refusal: row.refusal},
					relays: map[string]chan error{},
				}
				deps, registry := countingRefusals(Deps{LaneWindow: 200, Intents: p.relay})
				if row.pausesForward {
					p.handOn = make(chan struct{})
					deps.clock = p.now
					defer p.handForwardOn()
				}
				chains := row.chains(p)
				done := make(chan struct{})
				go func() {
					sendChains(ctx, deps, unfenced{}, uuid.Nil, p.sender, chains, func(string) {})
					close(done)
				}()
				synctest.Wait()
				if row.before != nil {
					row.before(t, p)
					synctest.Wait()
				}
				cancel()
				synctest.Wait()
				select {
				case <-done:
					if row.holds {
						t.Fatal("the pass returned at the stop while a batch, a relay or a send's answer it waits for was still on its way")
					}
				default:
					if !row.holds {
						t.Fatal("the pass waited past the stop for an answer the stop leaves uncounted")
					}
				}
				if row.after != nil {
					row.after(t, p)
				}
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("the pass did not return once every batch and relay it started had ended")
				}
				for index, want := range row.want {
					for send, state := range want {
						if got := chains[index].sends[send].state; got != state {
							t.Errorf("chain %d's send %d settled in state %d, want %d", index, send, got, state)
						}
					}
				}
				if got := len(p.sender.plain); got != row.singles {
					t.Errorf("the pass made %d single publishes, want %d", got, row.singles)
				}
				var counted []string
				for _, line := range strings.Split(failureReasons(t, registry), "\n") {
					if strings.HasPrefix(line, "envoy_dispatch_outbox_publish_failures_total{") {
						counted = append(counted, line)
					}
				}
				if !slices.Equal(counted, row.counted) {
					t.Errorf("counted publish failures %q, want %q", counted, row.counted)
				}
				if row.sent != nil {
					var events []*batchEvent
					for _, c := range chains {
						for _, send := range c.sends {
							events = append(events, send.event)
						}
					}
					var first, last int64
					if len(row.sent) > 0 {
						first, last = slices.Min(row.sent), slices.Max(row.sent)
					}
					if sent, firstID, lastID := sentRange(events); sent != len(row.sent) || firstID != first || lastID != last {
						t.Errorf("the pass counts %d events sent, ids %d to %d; want %d, ids %d to %d", sent, firstID, lastID, len(row.sent), first, last)
					}
				}
				if row.check != nil {
					row.check(t, p, chains)
				}
			})
		})
	}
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
