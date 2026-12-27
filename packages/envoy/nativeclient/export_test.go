package nativeclient

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// What the package's external tests reach of a Session's inside: its link, so a test hands a
// session a fake connection; the adapter of the module's clock; its position read and the parse
// of a direct get's answer; the decoder of an agent-stream control; the carrying out of one
// effect; and the machine's view of a held role mailbox.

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
	// ExpiryFloor is the claim's expiry floor, which moves neither.
	Committed   uint64
	Passed      uint64
	ExpiryFloor uint64
	// MailboxStreamID is the identity the traversal is bound to.
	MailboxStreamID string
	// Reading is an ordered role read in progress.
	Reading bool
	// Pending is the receipt sent and not yet completed, 0 for none, and Queued the receipts behind
	// it, in stored order.
	Pending uint64
	Queued  []uint64
	// Buffered are the frames taken and not given to the host yet, by sequence, in arrival order.
	Buffered []uint64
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
		ExpiryFloor:      mb.floor,
		MailboxStreamID:  mb.stream,
		Reading:          mb.reading,
	}
	for _, q := range mb.queue {
		v.Queued = append(v.Queued, q.seq)
	}
	if mb.receipt != nil {
		v.Pending = mb.receipt.seq
	}
	for _, e := range mb.buf {
		if e.framed() {
			v.Buffered = append(v.Buffered, e.frame.Sequence)
		}
	}
	return v, true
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
// quiet: with no role, no change, no challenge, no predecessor mail, no host call and no position
// write in progress.
func CloneQuiet(m *Machine) *Machine {
	n := *m
	n.armed = maps.Clone(m.armed)
	n.newerFormats = maps.Clone(m.newerFormats)
	n.toldGaps = maps.Clone(m.toldGaps)
	n.contexts = make(map[string]*contextState, len(m.contexts))
	for id, c := range m.contexts {
		if len(c.roles)+len(c.released)+len(c.changes)+len(c.notices) > 0 || c.reg != nil || c.challenge != nil || c.retiring != nil ||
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

// DropRoleReceipts drops each receipt context cid's role mailboxes owe, pending or queued, in
// memory alone: it stands for a machine that loses a receipt it owes.
func DropRoleReceipts(m *Machine, cid string) {
	for _, r := range m.contexts[cid].roles {
		for _, mb := range r.mailboxes {
			mb.receipt, mb.queue = nil, nil
		}
	}
}

// ClaimRoleReceipts marks the pending receipt of each of context cid's role mailboxes answered
// input_claimed, in memory alone: it stands for a machine that keeps such a receipt in a context a
// scope change stops.
func ClaimRoleReceipts(m *Machine, cid string) {
	for _, r := range m.contexts[cid].roles {
		for _, mb := range r.mailboxes {
			if mb.receipt != nil {
				mb.receipt.state = receiptClaimed
			}
		}
	}
}

// StopRoleRead ends the ordered read of each of context cid's role mailboxes with no page of it in
// flight, and leaves the mailbox owing a read (owed), wanting one (wanted) or neither, in memory
// alone: it stands for a machine that owes a role read and never sends it, or ends one too soon.
func StopRoleRead(m *Machine, cid string, owed, wanted bool) {
	for _, r := range m.contexts[cid].roles {
		for _, mb := range r.mailboxes {
			mb.read, mb.readHold, mb.owed, mb.reading = nil, false, owed, wanted
		}
	}
}

// HostLane is one lane of host calls a machine holds: a context's own (Mailbox "") or one of its
// role mailboxes, a released one included.
type HostLane struct {
	Context, Mailbox string
	// Item is the ticket of the copy or gap the lane holds for the host, 0 for none and for a
	// refused copy; Waiting says the host answered it wait or error, so it waits to go again.
	Item    uint64
	Waiting bool
	// Refused says the lane's item is a refused copy, which waits for its dead letter or its
	// refusal receipt, and Sendable that the context's connection and identity let its dead letter
	// go now.
	Refused  bool
	Sendable bool
	// Question and Overlap are the tickets of the context's question over a missing head and of
	// the recovery report that overlaps a Handle, 0 for none, on the context's own lane alone.
	Question, Overlap uint64
	// Receipt says the mailbox owes a role receipt: one sent, waiting for its retry or of unknown
	// result, or one queued behind it or for its turn. Claimed says the pending receipt waits to go
	// again after an input_claimed answer, and Leaving that a scope change stops the lane's
	// context. Ended says the role's pair ended, so the mailbox takes nothing. ReadHold says the
	// mailbox's ordered read waits for its timer before it asks again. ReadOwed says the mailbox
	// owes or wants an ordered read, Replacing that it owes the report of a new identity, Page that
	// a page of its read is in flight, FormatWaiting that a newer-format copy stops the context's
	// reads, Untold that the host has not taken the start's saved source place yet, and Telling that
	// it was given that place. Message says the item is a message rather than a gap, Checking that
	// the context's own-loss check is open, and Admitting that a registration's answer waits to be
	// taken.
	Receipt       bool
	Claimed       bool
	Leaving       bool
	Ended         bool
	ReadHold      bool
	ReadOwed      bool
	Replacing     bool
	Page          bool
	FormatWaiting bool
	Untold        bool
	Telling       bool
	Message       bool
	Checking      bool
	Admitting     bool
}

// HostLanes is every lane of host calls m holds, by context in order.
func HostLanes(m *Machine) []HostLane {
	var lanes []HostLane
	for _, id := range slices.Sorted(maps.Keys(m.contexts)) {
		c := m.contexts[id]
		own := HostLane{Context: id, Waiting: c.hostWaiting, Question: c.question, Leaving: c.leaving(), Untold: !c.source.told, Telling: c.source.ticket != 0, Checking: c.lossCheck != lossChecked,
			Admitting: slices.ContainsFunc(c.notices, func(n notice) bool { return n.kind == noticeRegistered })}
		if it := c.item; it != nil {
			own.Refused = it.refusal != nil
			if own.Refused {
				own.Sendable = c.subscribed && it.frame != nil && c.held == it.frame.MailboxStreamID
			} else {
				own.Item = it.ticket
			}
		}
		if o := c.overlap; o != nil {
			own.Overlap = o.ticket
		}
		lanes = append(lanes, own)
		mailboxes := slices.Clone(c.released)
		for _, r := range c.roles {
			mailboxes = append(mailboxes, r.mailboxes...)
		}
		for _, mb := range mailboxes {
			lane := HostLane{Context: id, Mailbox: mb.subject, Waiting: mb.hostWaiting, Receipt: mb.receipt != nil || len(mb.queue) > 0, Ended: mb.role.ended, ReadHold: mb.readHold, Leaving: mb.role.left,
				ReadOwed: mb.owed || mb.reading, Replacing: mb.replacing != "", Page: mb.read != nil && !mb.read.closed, FormatWaiting: c.formatWaiting, Untold: !c.source.told, Checking: c.lossCheck != lossChecked}
			lane.Claimed = mb.receipt != nil && mb.receipt.state == receiptClaimed
			if it := mb.item; it != nil {
				lane.Refused, lane.Message = it.refused(), it.entry.copy != nil
				if !lane.Refused {
					lane.Item = it.ticket
				}
			}
			lanes = append(lanes, lane)
		}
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

// SessionRoleView is the session's machine's RoleView, read on the session's owner loop.
func SessionRoleView(ctx context.Context, s *Session, cid, project, role string) (RoleView, bool, error) {
	type view struct {
		v  RoleView
		ok bool
	}
	got, err := onLoop(s, ctx, func() view {
		v, ok := s.m.RoleView(cid, project, role)
		return view{v, ok}
	})
	return got.v, got.ok, err
}
