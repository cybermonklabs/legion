//go:build natslive

package waya

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type writeKind string

const (
	copyWrite  writeKind = "copy"
	rowWrite   writeKind = "row"
	placeWrite writeKind = "place"
)

// heldWrite is a write that a slice has decided and that no store has seen yet.
type heldWrite struct {
	kind      writeKind
	session   string
	copy      native.CopyHeader
	gap       native.FanoutGap
	condition uint64
	row       native.FanoutRow
	place     native.FanoutPlace
	// end is the last number of the mailboxes as a copy came to the gate. Until the copy has an answer, no place passes it.
	end uint64

	// unheard, where it is set, takes the store's answer away from the slice, whose request ends without one as it closes.
	unheard chan struct{}
	land    chan struct{}
	done    chan stored
}

// stored is the store's answer to a write, also where the slice does not hear it.
type stored struct {
	outcome state.Outcome
	err     error
}

var outcomes = [...]string{state.Unknown: "does not answer", state.Stored: "keeps", state.Refused: "refuses"}

func (w *heldWrite) String() string {
	switch w.kind {
	case copyWrite:
		if w.copy.Kind == native.SessionLiveGap {
			return fmt.Sprintf("the gap %s through log number %d on condition %d", w.gap.Reason, w.gap.LastLostLogSeq, w.condition)
		}
		return fmt.Sprintf("a %s of log number %d on condition %d", w.copy.Kind, w.copy.LogSeq, w.condition)
	case rowWrite:
		return fmt.Sprintf("a row with copy %d, log number %d and list number %d", w.row.Copy, w.row.LogSeq, numbersOf(w.row).list)
	default:
		return fmt.Sprintf("a place with log number %d and mailbox number %d", w.place.LogSeq, w.place.MailboxSeq)
	}
}

// gate holds each write of a slice until a step of the model lets it land. The slice ends a request after some seconds,
// and the gate does not: how long a step of the model takes changes no order.
type gate struct {
	over    <-chan struct{}
	mu      sync.Mutex
	held    []*heldWrite
	changed chan struct{}
}

func newGate(over <-chan struct{}) *gate { return &gate{over: over, changed: make(chan struct{})} }

func (g *gate) pass(w *heldWrite, store func() (state.Outcome, error)) error {
	w.land, w.done = make(chan struct{}), make(chan stored, 1)
	g.mu.Lock()
	g.held = append(g.held, w)
	close(g.changed)
	g.changed = make(chan struct{})
	g.mu.Unlock()
	select {
	case <-w.land:
	case <-g.over:
		return context.Canceled
	}
	outcome, err := store()
	w.done <- stored{outcome: outcome, err: err}
	if w.unheard != nil {
		select {
		case <-w.unheard:
		case <-g.over:
		}
		return nats.ErrTimeout
	}
	return err
}

// find gives the oldest held write that fits, and what is closed when another write comes.
func (g *gate) find(fits func(*heldWrite) bool) (*heldWrite, <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if at := slices.IndexFunc(g.held, fits); at >= 0 {
		return g.held[at], g.changed
	}
	return nil, g.changed
}

func (g *gate) await(ctx context.Context, fits func(*heldWrite) bool) (*heldWrite, error) {
	for {
		w, changed := g.find(fits)
		if w != nil {
			return w, nil
		}
		select {
		case <-changed:
		case <-g.over:
			return nil, context.Canceled
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// next waits for the oldest held write of a session, or of the slice, and leaves it held.
func (g *gate) next(ctx context.Context, kind writeKind, session string) (*heldWrite, error) {
	w, err := g.await(ctx, func(w *heldWrite) bool { return w.kind == kind && w.session == session })
	if err != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		return nil, fmt.Errorf("the slice has sent no %s for %q, and has sent %v: %w", kind, session, g.held, err)
	}
	return w, nil
}

// land gives w to its store, and wants the store to keep it or to refuse it.
func (g *gate) land(ctx context.Context, w *heldWrite, keeps bool) error {
	want := state.Refused
	if keeps {
		want = state.Stored
	}
	g.mu.Lock()
	g.held = slices.DeleteFunc(g.held, func(held *heldWrite) bool { return held == w })
	g.mu.Unlock()
	close(w.land)
	select {
	case answer := <-w.done:
		if answer.outcome != want {
			return fmt.Errorf("the store %s %s (%v), and in the model it %s it", outcomes[answer.outcome], w, answer.err, outcomes[want])
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("no answer for %s: %w", w, ctx.Err())
	}
}

// gatedState holds each row and each place that changes a number of the model. The slice also writes them for what the
// model does not have, such as a time, and such a write is no step of the model and passes at once.
type gatedState struct {
	slice.State
	gate   *gate
	placed native.FanoutPlace
}

// rowNumbers is the part of a row that the model has.
type rowNumbers struct{ copy, log, list uint64 }

func numbersOf(row native.FanoutRow) rowNumbers {
	numbers := rowNumbers{copy: row.Copy, log: row.LogSeq}
	if row.List != nil {
		numbers.list = row.List.LogSeq
	}
	return numbers
}

func (s *gatedState) WriteRow(ctx context.Context, slice int, session string, row native.FanoutRow, revision uint64) (answer state.Answer, err error) {
	if stored, _, err := s.State.ReadRow(ctx, slice, session); err == nil && numbersOf(stored) == numbersOf(row) {
		return s.State.WriteRow(ctx, slice, session, row, revision)
	}
	gateErr := s.gate.pass(&heldWrite{kind: rowWrite, session: session, row: row}, func() (state.Outcome, error) {
		answer, err = s.State.WriteRow(context.WithoutCancel(ctx), slice, session, row, revision)
		return answer.Outcome, err
	})
	return answer, gateErr
}

func (s *gatedState) WritePlace(ctx context.Context, slice int, place native.FanoutPlace, owner state.Owner) (answer state.Answer, err error) {
	if place.LogSeq == s.placed.LogSeq && place.MailboxSeq == s.placed.MailboxSeq {
		return s.State.WritePlace(ctx, slice, place, owner)
	}
	gateErr := s.gate.pass(&heldWrite{kind: placeWrite, place: place}, func() (state.Outcome, error) {
		if answer, err = s.State.WritePlace(context.WithoutCancel(ctx), slice, place, owner); answer.Outcome == state.Stored {
			s.placed = place
		}
		return answer.Outcome, err
	})
	return answer, gateErr
}

type gatedMail struct {
	jetstream.JetStream
	gate *gate
	rig  *fanoutRig
}

func outcomeOf(err error) state.Outcome {
	var answer *jetstream.APIError
	switch {
	case err == nil:
		return state.Stored
	case errors.As(err, &answer) && (answer.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || answer.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant):
		return state.Refused
	}
	return state.Unknown
}

func (m gatedMail) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (ack *jetstream.PubAck, err error) {
	header, err := native.ParseCopyHeader(msg.Header)
	if err != nil {
		return nil, err
	}
	condition, err := strconv.ParseUint(msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader), 10, 64)
	if err != nil {
		return nil, err
	}
	end, err := m.rig.mailboxEnd(ctx)
	if err != nil {
		return nil, err
	}
	w := &heldWrite{kind: copyWrite, session: m.rig.sessionOf(msg.Subject), copy: header, condition: condition, end: end}
	if header.Kind == native.SessionLiveGap {
		if w.gap, err = native.DecodeFanoutGap(msg.Data); err != nil {
			return nil, err
		}
	}
	gateErr := m.gate.pass(w, func() (state.Outcome, error) {
		ack, err = m.JetStream.PublishMsg(context.WithoutCancel(ctx), msg, opts...)
		return outcomeOf(err), err
	})
	if gateErr != nil {
		return nil, gateErr
	}
	return ack, nil
}
