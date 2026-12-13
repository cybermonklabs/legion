package nativeclient

import (
	"context"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// What the package's external tests reach of a Session's inside: its link, so a test hands a
// session a fake connection; the adapter of the module's clock; its position read and the parse
// of a direct get's answer; the decoder of an agent-stream control; the carrying out of one
// effect; and the machine's view of a held role mailbox.

// Link is the connection a session drives (link), which a test's fake implements.
type Link = link

// PositionRead is what a read of a context's position found (positionRead).
type PositionRead = positionRead

// StartWith is Start with clk, the module's clock (clock.Real or a test's clocktest.Fake), and
// with dial for the dial of each connection, which is told of the connection's loss by lost and of
// each asynchronous error by failed.
func StartWith(ctx context.Context, cfg SessionConfig, clk clock.Clock, dial func(ctx context.Context, cid string, lost func(), failed func(error)) (Link, error)) (*Session, error) {
	return start(ctx, cfg, moduleClock{clk}, func(ctx context.Context, cid string, events linkEvents) (link, error) {
		return dial(ctx, cid, events.lost, events.failed)
	})
}

// AdaptClock is c, a clock of the module's, as a session's Clock (moduleClock).
func AdaptClock(c clock.Clock) Clock { return moduleClock{c} }

// ReadPosition is readPosition, the one read of a context's position.
func ReadPosition(ctx context.Context, conn *nats.Conn, sid, cid string) (PositionRead, error) {
	return readPosition(ctx, conn, sid, cid)
}

// PositionAnswer is positionAnswer, what a direct get's answer says a position key holds.
func PositionAnswer(key string, msg *nats.Msg) (PositionRead, error) {
	return positionAnswer(key, msg)
}

// DecodeControl is decodeControl.
func DecodeControl(msg *nats.Msg) (AgentStreamControl, error) {
	return decodeControl(msg)
}

// Apply carries out effect e on s's loop, as if s's machine had returned it, and returns once it
// has.
func Apply(s *Session, e Effect) bool {
	applied := make(chan struct{})
	if !s.post(func() {
		s.apply(e)
		close(applied)
	}) {
		return false
	}
	select {
	case <-applied:
		return true
	case <-s.done:
		return false
	}
}

// RoleView is a copy of one held role mailbox's state.
type RoleView struct {
	// HolderGeneration and HolderEpoch are the lease's epoch pair the context holds, and Ended
	// says a refusal or a lease read ended it.
	HolderGeneration uint64
	HolderEpoch      uint64
	Ended            bool
	// Committed is the project's committed role position, which only the lease moves: a claim
	// answer or a receipt's success. Passed is how far the mailbox's stored order is passed, by
	// handled copies, recorded gaps and recorded retention descriptors, at or above Committed.
	Committed uint64
	Passed    uint64
	// MailboxStreamID is the identity the traversal is bound to.
	MailboxStreamID string
	// Reading is an ordered role read in progress.
	Reading bool
	// Pending is the receipt sent and not yet completed, 0 for none, and Queued the receipts behind
	// it, in stored order.
	Pending uint64
	Queued  []uint64
}

// RoleView is a copy of the state of context ctx's role mailbox of project and role, and false
// for one the context does not hold.
func (m *Machine) RoleView(ctx, project, role string) (RoleView, bool) {
	c, ok := m.contexts[ctx]
	if !ok {
		return RoleView{}, false
	}
	subject, err := native.RoleMailboxSubject(project, role)
	if err != nil {
		return RoleView{}, false
	}
	mb := c.roleMailbox(subject)
	if mb == nil {
		return RoleView{}, false
	}
	v := RoleView{
		HolderGeneration: mb.role.generation,
		HolderEpoch:      mb.role.epoch,
		Ended:            mb.role.ended,
		Committed:        mb.committed,
		Passed:           mb.reach(),
		MailboxStreamID:  mb.stream,
		Reading:          mb.reading,
	}
	for _, q := range mb.queue {
		v.Queued = append(v.Queued, q.seq)
	}
	if mb.receipt != nil {
		v.Pending = mb.receipt.seq
	}
	return v, true
}

func ActivationPoint(m *Machine, cid string) (uint64, bool) {
	c := m.contexts[cid]
	if c == nil {
		return 0, false
	}
	return c.act.point, c.act.known
}

// Reading directly from the test would race the session's owner loop.
func SessionActivationPoint(s *Session, cid string) (uint64, bool) {
	type point struct {
		seq   uint64
		known bool
	}
	read := make(chan point, 1)
	if !s.post(func() {
		seq, known := ActivationPoint(s.m, cid)
		read <- point{seq, known}
	}) {
		return 0, false
	}
	select {
	case got := <-read:
		return got.seq, got.known
	case <-s.done:
		return 0, false
	}
}

func DiagnosticState(s *Session, ctx context.Context) string {
	state, err := onLoop(s, ctx, func() string {
		var out strings.Builder
		fmt.Fprintf(&out, "timers=%+v\n", s.m.armed)
		for id, c := range s.m.contexts {
			fmt.Fprintf(&out, "context=%s state=%+v attempt=%+v tail=%+v item=%+v writing=%+v\n", id, c, c.attempt, c.tail, c.item, c.writing)
			for i, e := range c.buf {
				fmt.Fprintf(&out, "buffer[%d]=%+v\n", i, e)
			}
		}
		return out.String()
	})
	if err != nil {
		return "state unavailable: " + err.Error()
	}
	return state
}
