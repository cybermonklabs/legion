package nativeclient

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

// What the package's external tests reach of a Session's inside: its link, so a test hands a
// session a fake connection; the adapter of the module's clock; its position read and the parse
// of a direct get's answer; the decoder of an agent-stream control; and the carrying out of one
// effect.

// Link is the connection a session drives (link), which a test's fake implements.
type Link = link

// SourceTold says the host has taken the saved source place of context cid's start.
func SourceTold(m *Machine, cid string) bool {
	c := m.contexts[cid]
	return c != nil && c.source.told
}

// InputTime is the time input in came.
func InputTime(in Input) time.Time { return in.when() }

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

// SetActivated sets context cid's activated, in memory alone: true stands for a machine that
// activates where no rule lets a marker, false for one that passes its point and does not take it.
func SetActivated(m *Machine, cid string, activated bool) {
	m.contexts[cid].pos.Activated = activated
}

// LoseMailboxSeq sets context cid's mailbox_seq to 0 in memory alone: it stands for a machine that
// loses the mailbox_seq its last position write kept.
func LoseMailboxSeq(m *Machine, cid string) {
	m.contexts[cid].pos.MailboxSeq = 0
}

// CloneQuiet is a machine that goes on from where m stands and shares nothing with it that a step
// changes, so a test steps one machine in two directions. It panics unless each context of m is
// quiet: with no change, no challenge, no predecessor mail, no host call and no position
// write in progress.
func CloneQuiet(m *Machine) *Machine {
	n := *m
	n.armed = maps.Clone(m.armed)
	n.newerFormats = maps.Clone(m.newerFormats)
	n.toldGaps = maps.Clone(m.toldGaps)
	n.contexts = make(map[string]*contextState, len(m.contexts))
	for id, c := range m.contexts {
		if len(c.changes)+len(c.notices) > 0 || c.reg != nil || c.challenge != nil || c.retiring != nil ||
			c.item != nil || c.overlap != nil || c.writing != nil || c.writeQueued || c.inherited.attempt != nil || c.successor != nil || c.predecessor != nil || c.returning != nil {
			panic(fmt.Sprintf("nativeclient: context %s has work in progress that CloneQuiet does not copy", id))
		}
		d := *c
		d.buf, d.kept.buf = copiedEntries(c.buf), copiedEntries(c.kept.buf)
		d.unexpectedDeadLetters = maps.Clone(c.unexpectedDeadLetters)
		d.pairMarker, d.tail, d.attempt = copied(c.pairMarker), copied(c.tail), copied(c.attempt)
		n.contexts[id] = &d
	}
	return &n
}

func copiedEntries(entries []*entry) []*entry {
	out := make([]*entry, len(entries))
	for i, e := range entries {
		out[i] = copied(e)
	}
	return out
}

func copied[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// HostLane is a context's one lane of host calls, and what its next call waits for.
type HostLane struct {
	Context string
	// Item is the ticket of the copy or gap the lane holds for the host, 0 for none and for a
	// refused copy; Waiting says the host answered it wait or error, so it waits to go again.
	Item    uint64
	Waiting bool
	// Refused says the lane's item is a refused copy, which waits for its dead letter, and Sendable
	// that the context's connection and identity let that dead letter go now.
	Refused  bool
	Sendable bool
	// Question and Overlap are the tickets of the context's question over a missing head and of
	// the recovery report that overlaps a Handle, 0 for none.
	Question, Overlap uint64
	// Leaving says a scope change stops the context, Untold that the host has not taken the start's
	// saved source place yet, Telling that it was given that place, Checking that the context's
	// own-loss check is open, and Admitting that a registration's answer waits to be taken.
	Leaving   bool
	Untold    bool
	Telling   bool
	Checking  bool
	Admitting bool
}

// HostLanes is the lane of each context m holds, in context order.
func HostLanes(m *Machine) []HostLane {
	var lanes []HostLane
	for _, id := range slices.Sorted(maps.Keys(m.contexts)) {
		c := m.contexts[id]
		lane := HostLane{Context: id, Waiting: c.hostWaiting, Question: c.question, Leaving: c.leaving(), Untold: !c.source.told, Telling: c.source.ticket != 0, Checking: c.lossCheck != lossChecked,
			Admitting: slices.ContainsFunc(c.notices, func(n notice) bool { return n.kind == noticeRegistered })}
		if it := c.item; it != nil {
			lane.Refused = it.refusal != nil
			if lane.Refused {
				lane.Sendable = c.subscribed && it.frame != nil && c.held == it.frame.MailboxStreamID
			} else {
				lane.Item = it.ticket
			}
		}
		if o := c.overlap; o != nil {
			lane.Overlap = o.ticket
		}
		lanes = append(lanes, lane)
	}
	return lanes
}

// StepWith has the session that cfg starts step its machine through step, which calls
// (*Machine).Step, on the session's loop.
func StepWith(cfg *SessionConfig, step func(*Machine, Input) []Effect) {
	cfg.stepMachine = step
}

// PendingWithheld is context cid's withheld count the host has not been told, the request it
// counts, and the requests of the attempts in progress: its catch-up read's and its inherited
// read's.
func PendingWithheld(m *Machine, cid string) (request string, count uint64, live []string) {
	c := m.contexts[cid]
	if c == nil {
		return "", 0, nil
	}
	if a := c.attempt; a != nil {
		live = append(live, a.id)
	}
	if a := c.inherited.attempt; a != nil {
		live = append(live, a.request.Request)
	}
	return c.withheld.request, c.withheld.count, live
}

// TailPending reports whether context cid has a tail check outstanding. A heartbeat that falls due
// meanwhile sends none.
func TailPending(m *Machine, cid string) bool {
	c := m.contexts[cid]
	return c != nil && c.tail != nil
}

// SessionTailPending is TailPending of session s's machine, read on the session's owner loop.
func SessionTailPending(ctx context.Context, s *Session, cid string) (bool, error) {
	return onLoop(s, ctx, func() bool { return TailPending(s.m, cid) })
}

// InheritedPending reports whether context cid of session s has an inherited read wanted, waiting
// for its retry or open, read on the session's owner loop.
func InheritedPending(ctx context.Context, s *Session, cid string) (bool, error) {
	return onLoop(s, ctx, func() bool {
		c := s.m.contexts[cid]
		return c != nil && (c.inherited.wanted || c.inherited.attempt != nil)
	})
}

// PresenceWriting reports whether a presence write of session s is in flight, read on the session's
// owner loop. A presence period that falls due meanwhile writes none.
func PresenceWriting(ctx context.Context, s *Session) (bool, error) {
	return onLoop(s, ctx, func() bool { return s.presenceBusy })
}
