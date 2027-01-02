package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/roleresolution"
)

type stoppedPass struct {
	sender            *laneStateSender
	relays            map[string]chan error
	roleAnswers       chan rolesend.Answer
	failsBeforeTurn   map[string]error
	beforeTurn        map[string]model.IntentOutcome
	retriesUnsent     map[string]bool
	afterTurn         map[string]model.IntentOutcome
	taken             []laneStateBatch
	handOn            chan struct{}
	handOnce          sync.Once
	reads             atomic.Int32
	parks             atomic.Int32
	parkedAfterAnswer atomic.Bool
}

func (p *stoppedPass) now() time.Time {
	if p.reads.Add(1) > 2 {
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
	if outcome, ok := p.beforeTurn[intent.ID]; ok {
		return outcome, nil
	}
	if err := turn.Await(ctx); err != nil {
		return model.IntentOutcome{}, err
	}
	if p.retriesUnsent[intent.ID] {
		return model.IntentOutcome{Retry: true, Error: contracts.NoLiveSession, Unsent: true}, nil
	}
	turn.Release(true)
	if err := <-p.relays[intent.ID]; err != nil {
		return model.IntentOutcome{}, err
	}
	if outcome, ok := p.afterTurn[intent.ID]; ok {
		return outcome, nil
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

func laneStateKeep(owner string) *chain {
	return laneStateChainOf(owner, destination{
		subject: "notifications.role.reviewer", label: "role", id: "reviewer", role: "reviewer",
		forward: &roleForward{keptFor: "reviewer", resolvedAt: time.Now()},
	})
}

func (p *stoppedPass) servedForward(owner string) *chain {
	p.roleAnswers = make(chan rolesend.Answer, 1)
	return laneStateChainOf(owner, destination{
		subject: "notifications.role.reviewer", label: "role", id: "reviewer", role: "reviewer",
		forward: &roleForward{resolvedAt: time.Now(), service: &serviceSend{role: "reviewer"}},
	})
}

func (p *stoppedPass) Send(context.Context, rolesend.Request) rolesend.Answer { return <-p.roleAnswers }

type handoverReads struct {
	heldRoles
	claimed func(ctx context.Context) error
	kept    contracts.Envelope
}

func (r handoverReads) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	if err := r.claimed(ctx); err != nil {
		return roleresolution.RoleClaim{}, err
	}
	return r.heldRoles.RoleClaim(ctx, role)
}

func (handoverReads) NextStoredMessage(context.Context, string, uint64) (envoybustest.StoredMessage, error) {
	return envoybustest.StoredMessage{}, nats.ErrMsgNotFound
}

func (handoverReads) StoredMessageAt(context.Context, string, uint64) (envoybustest.StoredMessage, error) {
	return envoybustest.StoredMessage{}, nats.ErrMsgNotFound
}

func (r handoverReads) NextKeptMessage(_ context.Context, _ string, after uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	data, err := json.Marshal(r.kept)
	return envoybustest.StoredMessage{Sequence: after + 1, Data: data}, searched, err
}

func (handoverReads) ReadKeptRoleCursor(context.Context, string) (envoybustest.StoredKeptRoleCursor, error) {
	return envoybustest.StoredKeptRoleCursor{}, nil
}

func (handoverReads) ReadKeptClaim(context.Context, envoybustest.StoredKeptRoleCursor) (envoybustest.StoredMessage, error) {
	return envoybustest.StoredMessage{}, nats.ErrMsgNotFound
}

func (handoverReads) ReadKeptPredecessors(_ context.Context, after uint64, candidate envoybustest.StoredMessage) ([]envoybustest.StoredMessage, error) {
	if candidate.Sequence != after+1 {
		return nil, envoybustest.ErrUnacknowledged
	}
	return nil, nil
}

func (handoverReads) StreamID(context.Context) (string, error) { return "", envoybustest.ErrNoStreamID }

func TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop(t *testing.T) {
	batchStopped := &envoybustest.BatchStopError{Cause: errors.New("the stream denied the batch's second message")}
	timedOut := fmt.Errorf("%w: the acknowledgement timed out", envoybustest.ErrNotAcknowledged)
	pastDeadline := fmt.Errorf("%w: the hold's deadline passed before the batch's first message", envoybustest.ErrWindowDeadline)
	refused := fmt.Errorf("%w: past the max payload", envoybustest.ErrRefused)
	pinFailed := fmt.Errorf("%w: the window's pin found no connection", envoybustest.ErrUnavailable)
	connectionLost := fmt.Errorf("%w: the connection closed under the batch", envoybustest.ErrUnavailable)
	notConnected := fmt.Errorf("%w: nats: connection closed", envoybustest.ErrUnavailable)
	unsentFor := func(cause error) error { return fmt.Errorf("%w: %w", envoybustest.ErrUnsent, cause) }
	failedRead := fmt.Errorf("%w: load the attempt: the database refused the read", model.ErrRelayUnsent)
	untilTheStop := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	atOnce := func(context.Context) error { return nil }
	failing := func(context.Context) error { return errRoleBucketUnreachable }
	keepAcknowledged := func(t *testing.T, p *stoppedPass) { p.sender.give(p.sender.kept(t, 0), nil) }
	handoverRefused := func(cause error) func(*testing.T, *stoppedPass) {
		return func(t *testing.T, p *stoppedPass) {
			keepAcknowledged(t, p)
			synctest.Wait()
			p.sender.give(p.sender.request(t, 0), unsentFor(cause))
		}
	}
	end := func(index int, outcome envoybustest.BatchOutcome) func(*testing.T, *stoppedPass) {
		return func(t *testing.T, p *stoppedPass) { p.batch(t, index).answer <- outcome }
	}
	terminalReached := func(t *testing.T, _ *stoppedPass, chains []*chain) {
		t.Helper()
		second := chains[0].sends[1]
		if settled := (Deps{}).settleEvent(second.event, false); settled.state != published || !slices.Equal(settled.reached, []string{second.dest.subject}) {
			t.Errorf("the terminal relay's event settled %s with %v reached, want it published with its intent's destination", settled.state, settled.reached)
		}
	}
	leftToLaterPending := func(t *testing.T, _ *stoppedPass, chains []*chain) {
		t.Helper()
		send := chains[0].sends[0]
		settled := (Deps{}).settleEvent(send.event, false)
		if settled.state != blocked || settled.attempts != 0 || settled.failure != "" ||
			len(settled.reached) != 0 || len(settled.refused) != 0 ||
			settled.delay == nil || *settled.delay != mentionPendingDelay {
			t.Errorf("the relay's event settled %+v, want it blocked on the pending intent with no attempt, failure or destination recorded", settled)
		}
	}
	roleServicePending := func(t *testing.T, _ *stoppedPass, chains []*chain) {
		t.Helper()
		send := chains[0].sends[0]
		settled := (Deps{}).settleEvent(send.event, false)
		if settled.state != backedOff || settled.attempts != 1 || !strings.Contains(settled.failure, "Envoy could not take it") ||
			len(settled.reached) != 0 || len(settled.refused) != 0 || settled.delay == nil {
			t.Errorf("the relay's event settled %+v, want it backed off once while the role service waits, with no destination recorded", settled)
		}
	}
	for _, row := range []struct {
		name          string
		chains        func(p *stoppedPass) []*chain
		itemRefusals  []error
		refusal       error
		pausesForward bool
		pausesSettle  bool
		pausesProbe   bool
		claimed       func(ctx context.Context) error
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
			before:  end(0, envoybustest.BatchOutcome{Sent: 3, Stored: 3}),
			want:    [][]sendState{{reached, reached, reached}, {lost}},
			singles: 1,
		},
		{
			name:   "a run's covered sends answered after the stop",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			holds:  true,
			after:  end(0, envoybustest.BatchOutcome{Sent: 3, Stored: 3}),
			want:   [][]sendState{{lost, lost, lost}},
			sent:   []int64{1, 2, 3},
		},
		{
			name:   "a run the stop ended before it handed off any send",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			holds:  true,
			after:  end(0, envoybustest.BatchOutcome{Sent: 0}),
			want:   [][]sendState{{unsent, unsent, unsent}},
			sent:   []int64{},
		},
		{
			name:   "a run the stop ended once it handed off its first send",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			holds:  true,
			after:  end(0, envoybustest.BatchOutcome{Sent: 1}),
			want:   [][]sendState{{lost, unsent, unsent}},
			sent:   []int64{1},
		},
		{
			name:   "a run the stop ended once it handed off every send",
			chains: func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			holds:  true,
			after:  end(0, envoybustest.BatchOutcome{Sent: 3}),
			want:   [][]sendState{{lost, lost, lost}},
			sent:   []int64{1, 2, 3},
		},
		{
			name: "a run the reply path's fence refused before its first write",
			chains: func(*stoppedPass) []*chain {
				return []*chain{laneStateChain("T-1"), numberedFrom(11, laneStateChainOf("T-2", destination{subject: laneStateTopic("T-2")}, destination{subject: laneStateTopic("T-2")}))}
			},
			before: func(t *testing.T, p *stoppedPass) {
				p.batch(t, 0).answer <- envoybustest.BatchOutcome{Sent: 0, Err: envoybustest.ErrReplyPathShut}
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
				p.batch(t, 0).answer <- envoybustest.BatchOutcome{Sent: 0, Err: pastDeadline}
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
				p.sender.give(p.sender.single(t, 0), unsentFor(envoybustest.ErrReplyPathShut))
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
			name: "a single publish nats.go refused before its write for a cause of its own, which can come again on every scan",
			chains: func(*stoppedPass) []*chain {
				return []*chain{laneStateSingle("T-1"), numberedFrom(11, laneStateSingle("T-2"))}
			},
			before: func(t *testing.T, p *stoppedPass) {
				p.sender.give(p.sender.single(t, 0), unsentFor(nats.ErrHeadersNotSupported))
				synctest.Wait()
				p.sender.give(p.sender.single(t, 1), nil)
			},
			want:    [][]sendState{{failed}, {reached}},
			singles: 2,
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{11},
			check: func(t *testing.T, _ *stoppedPass, chains []*chain) {
				refused := chains[0].sends[0]
				if settled := (Deps{}).settleEvent(refused.event, false); settled.state != backedOff || refused.connection {
					t.Errorf("the refused publish's event settled %s with the connection fact %t, want it backed off with none",
						settled.state, refused.connection)
				}
			},
		},
		{
			name:    "a run whose commit the bus never handed off, the connection closing under it",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, envoybustest.BatchOutcome{Sent: 2, Err: connectionLost}),
			want:    [][]sendState{{lost, lost, unsent}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1, 2},
		},
		{
			name:    "a run the connection was lost under before its first write",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, envoybustest.BatchOutcome{Sent: 0, Err: connectionLost}),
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
			after:  end(0, envoybustest.BatchOutcome{Sent: 3, Stored: 3}),
			want:   [][]sendState{{reached, reached, lost}},
		},
		{
			name:    "a run's uncovered send answered before the stop goes alone (B7)",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, envoybustest.BatchOutcome{Sent: 3, Stored: 1, Err: batchStopped}),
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
			before:  end(0, envoybustest.BatchOutcome{Sent: 2, Stored: 1, Err: batchStopped}),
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
				p.batch(t, 0).answer <- envoybustest.BatchOutcome{Sent: 3, Stored: 1, Err: batchStopped}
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
				p.batch(t, 0).answer <- envoybustest.BatchOutcome{Sent: 1, Stored: 1, Err: batchStopped}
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
			after:  end(0, envoybustest.BatchOutcome{Sent: 3, Stored: 1, Err: batchStopped}),
			want:   [][]sendState{{reached, lost, lost}},
		},
		{
			name:    "a run's send held behind a send of its batch that failed, the batch having handed it off",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, envoybustest.BatchOutcome{Sent: 3, Stored: 1, Err: timedOut}),
			want:    [][]sendState{{reached, failed, held}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1, 2, 3},
		},
		{
			name:    "a run's send held behind a send of its batch that failed, the batch never having handed it off",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1")} },
			before:  end(0, envoybustest.BatchOutcome{Sent: 2, Stored: 1, Err: timedOut}),
			want:    [][]sendState{{reached, failed, held}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1, 2},
		},
		{
			name:    "a run's sends behind a send that met a lost connection before the stop",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateChain("T-1"), laneStateSingle("T-2")} },
			before:  end(0, envoybustest.BatchOutcome{Sent: 3, Err: connectionLost}),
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
				p.batch(t, 0).answer <- envoybustest.BatchOutcome{Sent: 3, Stored: 3}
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
				p.batch(t, 0).answer <- envoybustest.BatchOutcome{Sent: 3, Stored: 3}
			},
			want: [][]sendState{{lost, lost, lost}, {lost}},
		},
		{
			name:   "a copy the role service may have stored, its answer lost after the stop",
			chains: func(p *stoppedPass) []*chain { return []*chain{p.servedForward("T-1")} },
			holds:  true,
			after: func(_ *testing.T, p *stoppedPass) {
				p.roleAnswers <- rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
			},
			want: [][]sendState{{lost}},
			sent: []int64{1},
			check: func(t *testing.T, _ *stoppedPass, chains []*chain) {
				if settled := (Deps{}).settleEvent(chains[0].sends[0].event, false); settled.state != released || settled.attempts != 1 {
					t.Errorf("the copy's event settled %s with %d attempts counted, want it released with one, which says that the copy may have arrived",
						settled.state, settled.attempts)
				}
			},
		},
		{
			name:   "a copy the role service stored, its answer in after the stop",
			chains: func(p *stoppedPass) []*chain { return []*chain{p.servedForward("T-1")} },
			holds:  true,
			after:  func(_ *testing.T, p *stoppedPass) { p.roleAnswers <- rolesend.Answer{Outcome: rolesend.Stored} },
			want:   [][]sendState{{reached}},
			sent:   []int64{1},
		},
		{
			name:    "a keep the stream acknowledged whose handover the stop cut at the role's claim",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateKeep("T-1")} },
			claimed: untilTheStop,
			before:  keepAcknowledged,
			want:    [][]sendState{{lost}},
		},
		{
			name:    "a keep the stream acknowledged whose handover the stop cut at its forward",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateKeep("T-1")} },
			claimed: atOnce,
			before:  keepAcknowledged,
			want:    [][]sendState{{lost}},
			check: func(t *testing.T, p *stoppedPass, _ []*chain) {
				p.sender.request(t, 0)
			},
		},
		{
			name:        "a keep the stream acknowledged whose handover failed a read, the stop coming while its probe ran",
			chains:      func(*stoppedPass) []*chain { return []*chain{laneStateKeep("T-1")} },
			claimed:     failing,
			pausesProbe: true,
			before:      keepAcknowledged,
			holds:       true,
			after:       func(_ *testing.T, p *stoppedPass) { close(p.sender.probing) },
			want:        [][]sendState{{lost}},
		},
		{
			name:    "a keep the stream acknowledged whose handover failed a read and whose probe answered before the stop",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateKeep("T-1")} },
			claimed: failing,
			before:  keepAcknowledged,
			want:    [][]sendState{{reached}},
		},
		{
			name:    "a keep the stream acknowledged whose handover the hold's deadline refused",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateKeep("T-1")} },
			claimed: atOnce,
			before:  handoverRefused(envoybustest.ErrWindowDeadline),
			want:    [][]sendState{{lost}},
		},
		{
			name:    "a keep the stream acknowledged whose handover the reply path's fence refused",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateKeep("T-1")} },
			claimed: atOnce,
			before:  handoverRefused(envoybustest.ErrReplyPathShut),
			want:    [][]sendState{{lost}},
		},
		{
			name:         "a keep whose cut handover answered before the pass saw the stop",
			chains:       func(*stoppedPass) []*chain { return []*chain{laneStateSingle("T-1"), laneStateKeep("T-2")} },
			claimed:      untilTheStop,
			pausesSettle: true,
			before: func(t *testing.T, p *stoppedPass) {
				keepAcknowledged(t, p)
				p.sender.give(p.sender.single(t, 0), nil)
			},
			holds:   true,
			after:   func(_ *testing.T, p *stoppedPass) { p.handForwardOn() },
			want:    [][]sendState{{reached}, {lost}},
			singles: 1,
		},
		{
			name:    "a keep whose handover forwarded the copy before the stop",
			chains:  func(*stoppedPass) []*chain { return []*chain{laneStateKeep("T-1"), laneStateSingle("T-2")} },
			claimed: atOnce,
			before: func(t *testing.T, p *stoppedPass) {
				keepAcknowledged(t, p)
				synctest.Wait()
				p.sender.give(p.sender.request(t, 0), nil)
			},
			want:    [][]sendState{{reached}, {lost}},
			singles: 1,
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
			name: "a terminal relay settled without a send before its turn and the stop, behind one that had not answered",
			chains: func(p *stoppedPass) []*chain {
				p.beforeTurn = map[string]model.IntentOutcome{"second": {Settled: true, State: model.IntentRefused, Unsent: true}}
				return []*chain{p.relayChain("T-1", "first", "second")}
			},
			after: func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			want:  [][]sendState{{lost, reached}},
			sent:  []int64{1},
			check: terminalReached,
		},
		{
			name: "a terminal relay settled without a send before its turn, behind one whose connection was lost",
			chains: func(p *stoppedPass) []*chain {
				p.beforeTurn = map[string]model.IntentOutcome{"second": {Settled: true, State: model.IntentRefused, Unsent: true}}
				return []*chain{p.relayChain("T-1", "first", "second")}
			},
			before:  func(_ *testing.T, p *stoppedPass) { p.relays["first"] <- connectionLost },
			want:    [][]sendState{{lost, reached}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1},
			check:   terminalReached,
		},
		{
			name: "a terminal relay settled without a send lets its chain continue with no loss before it",
			chains: func(p *stoppedPass) []*chain {
				p.beforeTurn = map[string]model.IntentOutcome{"second": {Settled: true, State: model.IntentRefused, Unsent: true}}
				return []*chain{p.relayChain("T-1", "first", "second", "third")}
			},
			before: func(_ *testing.T, p *stoppedPass) {
				close(p.relays["first"])
				close(p.relays["third"])
			},
			want:  [][]sendState{{reached, reached, reached}},
			sent:  []int64{1, 3},
			check: terminalReached,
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
				p.beforeTurn = map[string]model.IntentOutcome{"second": {Unsent: true}}
				return []*chain{p.relayChain("T-1", "first", "second")}
			},
			after: func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			want:  [][]sendState{{lost, unsent}},
			sent:  []int64{1},
		},
		{
			name: "a relay launched ahead that recorded its retry with no listener send, behind one that had not answered",
			chains: func(p *stoppedPass) []*chain {
				p.retriesUnsent = map[string]bool{"second": true}
				return []*chain{p.relayChain("T-1", "first", "second")}
			},
			after: func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			want:  [][]sendState{{lost, unsent}},
			sent:  []int64{1},
		},
		{
			name: "a relay launched ahead whose settle found its attempt another sender's after its send, behind one that had not answered",
			chains: func(p *stoppedPass) []*chain {
				p.afterTurn = map[string]model.IntentOutcome{"second": {}}
				return []*chain{p.relayChain("T-1", "first", "second")}
			},
			before: func(_ *testing.T, p *stoppedPass) { close(p.relays["second"]) },
			after:  func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			want:   [][]sendState{{lost, lost}},
			sent:   []int64{1, 2},
		},
		{
			name: "a relay launched ahead that sent, held behind one that failed its settle",
			chains: func(p *stoppedPass) []*chain {
				return []*chain{p.relayChain("T-1", "first", "second")}
			},
			before: func(_ *testing.T, p *stoppedPass) {
				p.relays["first"] <- errors.New("settle the intent: the database refused the write")
				close(p.relays["second"])
			},
			want:    [][]sendState{{failed, held}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{1, 2},
		},
		{
			name: "a relay that failed its first read before its turn, with no loss before it",
			chains: func(p *stoppedPass) []*chain {
				p.failsBeforeTurn = map[string]error{"first": failedRead}
				return []*chain{p.relayChain("T-1", "first")}
			},
			want:    [][]sendState{{failed}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`},
			sent:    []int64{},
		},
		{
			name: "a relay left to a later release before its turn, with no loss before it",
			chains: func(p *stoppedPass) []*chain {
				p.beforeTurn = map[string]model.IntentOutcome{"first": {LeftToLaterRelease: true, Unsent: true}}
				return []*chain{p.relayChain("T-1", "first")}
			},
			want:  [][]sendState{{waiting}},
			sent:  []int64{},
			check: leftToLaterPending,
		},
		{
			name: "a relay whose rows could not be read after its send and whose next try finds a later release's attempt, with no loss before it",
			chains: func(p *stoppedPass) []*chain {
				p.afterTurn = map[string]model.IntentOutcome{"first": {LeftToLaterRelease: true}}
				return []*chain{p.relayChain("T-1", "first")}
			},
			before: func(_ *testing.T, p *stoppedPass) { close(p.relays["first"]) },
			want:   [][]sendState{{waiting}},
			sent:   []int64{1},
			check:  leftToLaterPending,
		},
		{
			name: "a relay whose message the role service may have stored, with no loss before it",
			chains: func(p *stoppedPass) []*chain {
				p.beforeTurn = map[string]model.IntentOutcome{"first": {Retry: true, Error: "Envoy could not take it", AwaitsRoleService: true}}
				return []*chain{p.relayChain("T-1", "first")}
			},
			want:    [][]sendState{{failed}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="role_service"} 1`},
			sent:    []int64{1},
			check:   roleServicePending,
		},
		{
			name: "a relay that waits for the role service and made no send, with no loss before it",
			chains: func(p *stoppedPass) []*chain {
				p.beforeTurn = map[string]model.IntentOutcome{"first": {Retry: true, Error: "Envoy could not take it", AwaitsRoleService: true, Unsent: true}}
				return []*chain{p.relayChain("T-1", "first")}
			},
			want:    [][]sendState{{failed}},
			counted: []string{`envoy_dispatch_outbox_publish_failures_total{reason="role_service"} 1`},
			sent:    []int64{},
			check:   roleServicePending,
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
			refusal: unsentFor(envoybustest.ErrReplyPathShut),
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
				p.batch(t, 0).answer <- envoybustest.BatchOutcome{Sent: 3, Stored: 3}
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
					sender: newLaneStateSender(t, 2),
					relays: map[string]chan error{},
				}
				p.sender.itemRefusals, p.sender.refusal = row.itemRefusals, row.refusal
				deps, registry := countingRefusals(Deps{LaneWindow: 200, Intents: p.relay})
				if row.pausesForward {
					p.handOn = make(chan struct{})
					deps.clock = p.now
					defer p.handForwardOn()
				}
				if row.pausesProbe {
					p.sender.probing = make(chan struct{})
				}
				settled := func([]string) {}
				if row.pausesSettle {
					p.handOn = make(chan struct{})
					settled = func([]string) { <-p.handOn }
					defer p.handForwardOn()
				}
				chains := row.chains(p)
				if p.roleAnswers != nil {
					deps.RoleSender = p
					defer close(p.roleAnswers)
				}
				if row.claimed != nil {
					reads := handoverReads{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}, claimed: row.claimed}
					for _, c := range chains {
						if send := c.sends[0]; send.dest.forward != nil {
							reads.kept = routedEnvelope(send)
						}
					}
					deps.RoleClaims, deps.Sessions, deps.KeptLanes = reads, reads, reads
				}
				done := make(chan struct{})
				go func() {
					sendChains(ctx, deps, unfenced{}, uuid.Nil, p.sender, chains, settled)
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
					prior := &priorSends{}
					prior.startTurn(0)
					prior.note(events)
					for _, event := range events {
						if got, want := prior.mayInclude(event.event.ID), slices.Contains(row.sent, event.event.ID); got != want {
							t.Errorf("event %d counts as possibly sent before: %t, want %t", event.event.ID, got, want)
						}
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
func TestASendThatThePassesOwnStopEndedIsReleasedWithNoFailure(t *testing.T) {
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	deps, registry := countingRefusals(Deps{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cut := fmt.Errorf("the handover the stop cut: %w", ctx.Err())

	if verdict := judgeSend(ctx, deps, cut, "expired copy"); verdict != (sendVerdict{outcome: sendReleased}) {
		t.Errorf("a send the pass's own stop ended is judged %+v, want it released at once", verdict)
	}
	if lines := logs.Lines(cut.Error()); lines != "" {
		t.Errorf("a send the pass's own stop ended logged %q, want no line with its error", lines)
	}
	if reasons := failureReasons(t, registry); strings.Contains(reasons, "envoy_dispatch_outbox_publish_failures_total{") {
		t.Errorf("a send the pass's own stop ended counted a publish failure:\n%s", reasons)
	}
}
