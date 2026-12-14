package nativeclient

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The role adapter: the role mailboxes a context holds, one for each project of each role lease
// whose holder is the session. Role frames pass the same identity gate as the context's frames,
// since a role mailbox is a subject of the same ENVOY_MAILBOXES, and then each mailbox runs on its
// own, never through the context's position:
//
//   - A live role frame names the lease's holder and epoch pair; one at another pair is dropped
//     and counted. An ordered role read's frames are catch-up frames, taken only for the pending
//     read and in its request chain.
//   - Each mailbox keeps its committed role position, which only the lease moves (a claim answer
//     or a receipt's success), and how far its stored order is passed: by each copy the host
//     handled and each gap it recorded, and through each retention descriptor it recorded.
//   - A data copy at sequence s with stored predecessor p goes to the host only when p is passed;
//     one at or below that point is dropped as already handled; one whose p is not passed waits,
//     and the mailbox reads the gap through an ordered role read before it gives the host anything.
//   - Gap evidence (a role gap frame, a stored gap marker, a role read answer's gap) is reported
//     whatever the position, under its gap digest, once the items before it in stored order are
//     passed or the message it covers is. A recorded scalar gap passes its own sequence, so the
//     item whose predecessor names it follows, with no handled record and no receipt. A recorded
//     retention descriptor (from, through] passes every predecessor in it; it moves no position and
//     sends no receipt, and a replayed or wider one is reported again for the host's record to
//     answer.
//   - Each handled copy queues its receipt; the receipts go in stored order, one at a time. A
//     success completes the pending receipt, a retry sends it again after its interval, and no
//     answer within Periods.RoleAnswer, or a lost connection, leaves its result unknown until a
//     lease read decides: this session at the same pair sends it again, anything else ends the
//     pair with every receipt it holds, as a refusal does.
//   - A copy the host must never see, a family copy of the daemon's agent-input family (which a
//     role mailbox never holds by right) or one whose body is no envelope, takes its place in
//     stored order and queues a refusal receipt in place of the host's handling: a receipt that
//     carries the refusal's reason and detail (native.RoleReceiptRefusal), which goes in stored
//     order with the handled receipts and is answered, retried and recovered as they are. The role
//     service stores its dead letter and moves the project's position past it; only the role
//     service moves a role mailbox's position, so a role copy never goes to catch-up's dead-letter
//     intake. The mailbox gives nothing past the refused copy until that receipt's success, whose
//     position passes it as a handled receipt's success passes its copy.
//   - A new epoch inherits no receipt and reads each mailbox again from the position its lease
//     names; a new stream identity is shown as a stream_replaced gap, voids the recorded
//     descriptors, which are digests of the old identity, and reads the mailbox again from its
//     committed position.

// roleState is one role lease a context holds.
type roleState struct {
	name       string
	generation uint64
	epoch      uint64
	// ended says a receipt refusal or a lease read ended the held pair: the role takes nothing
	// until a RoleHeld names a new pair.
	ended bool
	// mailboxes are the role's project mailboxes, by project in order.
	mailboxes []*roleMailbox
}

// roleMailbox is one project's role mailbox of a held role.
type roleMailbox struct {
	role    *roleState
	project string
	subject string

	// committed is the project's committed role position, the claim's handled position or a
	// receipt's success. head is the last sequence the mailbox's stored order passed, at or above
	// committed, and spans the retention descriptors the host recorded under stream, through which
	// the traversal goes on (reach).
	committed uint64
	head      uint64
	spans     []span
	// floor is the claim's expiry floor. The role service answers data above committed and at or
	// below floor as expired gaps, never as data; it is neither a handled position nor gap evidence,
	// so it moves no position and sends no receipt.
	floor uint64
	// stream is the mailbox_stream_id the traversal is bound to, "" until the context holds one;
	// replacing is a new identity whose stream_replaced gap is owed.
	stream    string
	replacing string
	// run numbers the traversal: a new epoch or an ended pair starts another, and the host's
	// answer for an item taken in an earlier run moves nothing.
	run uint64

	// frameBuffer is every frame taken and not yet handled or dropped, in arrival order, with a
	// read answer's gap placed among the read's frames.
	frameBuffer

	// reading is an ordered read wanted or in progress, read its attempt, and readHold a read that
	// waits for its retry timer.
	reading  bool
	read     *roleRead
	readHold bool

	// item is the copy or gap with the host, hostWaiting one the host answered wait or error for.
	item        *roleItem
	hostWaiting bool

	// receipt is the receipt sent and not yet completed, queue the receipts behind it in stored
	// order, and lease the attempt of the lease read in flight, 0 for none.
	receipt *receipt
	queue   []receipt
	lease   uint64
}

// span is a recorded retention descriptor's interval (from, through].
type span struct {
	from, through uint64
}

// roleRead is one attempt of an ordered role read: its request id, its chain head (its cursor,
// then its last accepted frame), whether it takes frames still, and whether its answer completed
// it.
type roleRead struct {
	id     string
	head   uint64
	closed bool
	done   bool
}

// roleItem is the mailbox's copy or gap with the host, or the refused copy whose refusal receipt is
// queued or pending.
type roleItem struct {
	ticket uint64
	run    uint64
	entry  *entry
}

// refused says the item is a refused copy, which the host never sees.
func (it *roleItem) refused() bool {
	return it.entry.refusal != nil
}

type receiptState int

const (
	// receiptSent waits for its answer until its timer.
	receiptSent receiptState = iota
	// receiptRetry has a retry answer: the same receipt goes again at its timer.
	receiptRetry
	// receiptUnknown has no answer within Periods.RoleAnswer, or lost its connection: a lease
	// read decides it.
	receiptUnknown
)

// receipt is one receipt of a role mailbox: its message's sequence, the refusal a refused copy's
// receipt carries (nil for a handled copy's), and for the pending one its last attempt.
type receipt struct {
	seq     uint64
	refusal *native.RoleReceiptRefusal
	attempt uint64
	state   receiptState
}

// newRoleState is the state of held role h of session sid, or an error naming what h gets wrong.
func newRoleState(sid string, h HeldRole) (*roleState, error) {
	if !native.ValidSubjectToken(h.Role) {
		return nil, fmt.Errorf("role %q is not one subject token", h.Role)
	}
	if holder := h.Claim.Holder.Session; holder != sid {
		return nil, fmt.Errorf("role %q is held by session %q, not %q", h.Role, holder, sid)
	}
	r := &roleState{name: h.Role, generation: h.Claim.HolderGeneration, epoch: h.Claim.HolderEpoch}
	for _, project := range slices.Sorted(maps.Keys(h.Claim.Projects)) {
		subject, err := native.RoleMailboxSubject(project, h.Role)
		if err != nil {
			return nil, err
		}
		p := h.Claim.Projects[project]
		r.mailboxes = append(r.mailboxes, &roleMailbox{role: r, project: project, subject: subject,
			committed: p.HandledPosition, head: p.HandledPosition, floor: p.ExpiryFloor})
	}
	return r, nil
}

func (r *roleState) mailbox(subject string) *roleMailbox {
	return mailboxIn(r.mailboxes, subject)
}

func mailboxIn(mailboxes []*roleMailbox, subject string) *roleMailbox {
	for _, mb := range mailboxes {
		if mb.subject == subject {
			return mb
		}
	}
	return nil
}

func (c *contextState) role(name string) *roleState {
	for _, r := range c.roles {
		if r.name == name {
			return r
		}
	}
	return nil
}

// addRole adds r, keeping the roles in name order.
func (c *contextState) addRole(r *roleState) {
	i, _ := slices.BinarySearchFunc(c.roles, r.name, func(a *roleState, name string) int { return cmp.Compare(a.name, name) })
	c.roles = slices.Insert(c.roles, i, r)
}

func (c *contextState) roleMailbox(subject string) *roleMailbox {
	for _, r := range c.roles {
		if mb := r.mailbox(subject); mb != nil {
			return mb
		}
	}
	return nil
}

// roleReadOf is the role mailbox whose pending read has request id id.
func (c *contextState) roleReadOf(id string) *roleMailbox {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			if a := mb.read; a != nil && !a.closed && a.id == id {
				return mb
			}
		}
	}
	return nil
}

// roleItemOf is the role mailbox whose item with the host has ticket ticket.
func (c *contextState) roleItemOf(ticket uint64) *roleMailbox {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			if it := mb.item; it != nil && !it.refused() && it.ticket == ticket {
				return mb
			}
		}
	}
	return nil
}

// roleMailboxHolder is the context that holds role mailbox subject, or nil.
func (m *Machine) roleMailboxHolder(subject string) *contextState {
	for _, c := range m.contexts {
		if c.roleMailbox(subject) != nil {
			return c
		}
	}
	return nil
}

func (mb *roleMailbox) timer(c *contextState, kind TimerKind) Timer {
	return Timer{Kind: kind, Context: c.id, Mailbox: mb.subject}
}

// reach is how far the mailbox's stored order is passed: its head, and on through each recorded
// retention descriptor whose interval it reaches.
func (mb *roleMailbox) reach() uint64 {
	h := mb.head
	for moved := true; moved; {
		moved = false
		for _, s := range mb.spans {
			if s.from <= h && h < s.through {
				h, moved = s.through, true
			}
		}
	}
	return h
}

// record keeps the interval s of a retention descriptor the host recorded, unless an interval it
// holds already contains s: reach then moves no further with s than without it.
func (mb *roleMailbox) record(s span) {
	if !slices.ContainsFunc(mb.spans, func(h span) bool { return h.from <= s.from && s.through <= h.through }) {
		mb.spans = append(mb.spans, s)
	}
}

// receiptRequest is the request of receipt r at the held pair.
func (mb *roleMailbox) receiptRequest(r *receipt) native.RoleReceiptRequest {
	return native.RoleReceiptRequest{
		Role:             mb.role.name,
		Project:          mb.project,
		ReceiptSeq:       r.seq,
		HolderGeneration: mb.role.generation,
		HolderEpoch:      mb.role.epoch,
		Refusal:          r.refusal,
	}
}

// takeRole takes a frame of a role mailbox, whose header weighs size with its body data: only of
// a role mailbox the context holds, and a live role frame only at the held pair. A copy frame holds
// its copy or its permanent refusal.
func (m *Machine) takeRole(c *contextState, f native.Frame, data []byte, size int) {
	mb := c.roleMailbox(f.Subject)
	if mb == nil {
		m.count(c, CountWrongMailbox, f.Subject)
		return
	}
	if f.Kind == native.FrameKindRole {
		if rq := f.RoleRequest; mb.role.ended || rq.Holder != m.session || rq.HolderGeneration != mb.role.generation || rq.HolderEpoch != mb.role.epoch {
			m.count(c, CountWrongPair, fmt.Sprintf("%s.%d.%d", rq.Holder, rq.HolderGeneration, rq.HolderEpoch))
			return
		}
	} else if mb.role.ended {
		m.count(c, CountStaleFrame, f.CatchupRequestID)
		return
	}
	e := &entry{frame: f, size: size}
	switch {
	case f.Item.Copy != nil:
		e.copy, e.refusal, e.newer = m.decodeCopy(&f, data)
	case f.Item.Gap != nil:
		e.gap = &Gap{Kind: f.Item.Gap.Kind, MailboxStreamID: f.MailboxStreamID, MailboxSubject: f.Subject, MailboxSeq: f.Sequence, RoleGap: f.Item.Gap}
	}
	if m.overBound(&mb.frameBuffer, size) {
		m.roleOverflow(c, mb)
		return
	}
	c.arrivals++
	e.arrived = c.arrivals
	mb.push(e)
}

// roleOverflow discards the mailbox's buffer, the frame that would pass its bound with it, and
// reads the mailbox again from where its stored order is passed.
func (m *Machine) roleOverflow(c *contextState, mb *roleMailbox) {
	for _, e := range mb.buf {
		if e.framed() {
			m.count(c, CountBufferOverflow, "")
		}
	}
	m.count(c, CountBufferOverflow, "")
	mb.buf, mb.frames, mb.bytes = nil, 0, 0
	if a := mb.read; a != nil {
		// Its accepted frames are gone, so its answer completes no read.
		mb.read = nil
		m.disarmTimer(mb.timer(c, TimerRoleRead))
	}
	mb.reading = true
}

// decideRoles applies a tail answer naming identity id, sent when frame sentAt was the last to
// arrive, to each role mailbox as decide does to the context's frames: a frame of another identity
// that arrived before the request is dropped and counted, a later one waits for a tail answer of
// its own. A mailbox bound to another identity takes the stream_replaced path before any frame's
// sequence is used.
func (m *Machine) decideRoles(c *contextState, id string, sentAt uint64) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			for i := 0; i < len(mb.buf); {
				e := mb.buf[i]
				if !e.framed() || e.frame.MailboxStreamID == id {
					i++
					continue
				}
				if e.arrived <= sentAt {
					m.count(c, CountWrongIdentity, e.frame.MailboxStreamID)
					mb.remove(i)
					continue
				}
				e.state = entryWaiting
				i++
			}
			switch mb.stream {
			case "":
				mb.stream = id
			case id:
				mb.replacing = ""
			default:
				// The read in progress counts in the replaced stream's sequences, so it ends here, and so
				// does a refused copy with the refusal receipt it queued: the restarted traversal meets
				// the copy again, and its receipt then names it by its sequence under the new identity.
				m.endRoleRead(c, mb)
				if it := mb.item; it != nil && it.refused() {
					mb.item = nil
					if n := len(mb.queue); n > 0 && mb.queue[n-1].refusal != nil {
						mb.queue = mb.queue[:n-1]
					}
				}
				mb.replacing = id
			}
		}
	}
}

// routeRole moves the mailbox's waiting frames whose identity is decided, in arrival order, to
// the work they wait for, as route does for the context's frames: a catch-up frame to its read's
// chain, a live role frame to live handling.
func (m *Machine) routeRole(c *contextState, mb *roleMailbox, now time.Time) {
	for i := 0; i < len(mb.buf); {
		e := mb.buf[i]
		if e.state != entryWaiting {
			i++
			continue
		}
		if c.held == "" {
			return
		}
		if e.frame.MailboxStreamID != c.held {
			if c.tail == nil && !e.tailStarted {
				e.tailStarted = true
				m.sendTail(c, now, tailIdentity)
			}
			return
		}
		if mb.stream != c.held || mb.replacing != "" {
			return
		}
		if e.frame.Kind != native.FrameKindCatchup {
			e.state = entryLive
			i++
			continue
		}
		if m.chainRole(c, mb, e) {
			e.state = entryChained
			i++
			continue
		}
		mb.remove(i)
	}
}

// chainRole applies the catch-up chain rule to a role read's frame e, and counts it when it fails.
func (m *Machine) chainRole(c *contextState, mb *roleMailbox, e *entry) bool {
	a := mb.read
	switch {
	case a == nil || a.closed || e.frame.CatchupRequestID != a.id:
		m.count(c, CountStaleFrame, e.frame.CatchupRequestID)
		return false
	case e.frame.LastSequence != a.head:
		m.count(c, CountChainBreak, e.frame.CatchupRequestID)
		m.closeRoleRead(c, mb)
		return false
	}
	a.head = e.frame.Sequence
	return true
}

// pumpRoles moves each role mailbox as far as its state allows, then sends the read and the
// receipt it waits for.
func (m *Machine) pumpRoles(c *contextState, now time.Time) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			for !c.formatWaiting {
				m.routeRole(c, mb, now)
				if !m.nextRole(c, mb, now) {
					break
				}
			}
			if !c.formatWaiting {
				m.sendRoleRead(c, mb, now)
			}
			m.sendNextReceipt(c, mb, now)
		}
	}
}

// nextRole takes one step of the mailbox's work, and says whether it took one: the stream_replaced
// gap it owes, then while a read is in progress the items of its answered attempt, otherwise its
// live frames.
func (m *Machine) nextRole(c *contextState, mb *roleMailbox, now time.Time) bool {
	if mb.role.ended || mb.item != nil {
		return false
	}
	if mb.replacing != "" {
		m.giveRole(c, mb, &entry{gap: &Gap{Kind: native.GapKindStreamReplaced, MailboxStreamID: mb.replacing, MailboxSubject: mb.subject}})
		return true
	}
	state := entryLive
	if mb.reading {
		// The answer can name gap evidence below the read's first copy, even one whose predecessor
		// is passed, so none of the read's items goes to the host before the answer places that
		// evidence among them. An attempt that ended without its answer gives none of them: the
		// next attempt brings them again.
		if a := mb.read; a == nil || !a.done {
			if a == nil || !a.closed {
				return false
			}
			m.dropRoleChain(mb)
			mb.read = nil
			return true
		}
		state = entryChained
	}
	i := mb.first(state)
	if i < 0 {
		return mb.reading && m.endOfRoleRead(c, mb, now)
	}
	e := mb.buf[i]
	reach := mb.reach()
	if e.isCopy() && e.frame.Sequence <= reach {
		// At or behind the committed position, or a copy this traversal already handled.
		mb.remove(i)
		m.count(c, CountDuplicate, "")
		return true
	}
	if mb.waits(e, reach) {
		return m.roleWait(c, mb, now)
	}
	mb.remove(i)
	m.giveRole(c, mb, e)
	return true
}

// waits says entry e waits, the mailbox's stored order being passed to reach: a data copy for the
// item its predecessor names, and one at or below the claim's expiry floor for the ordered read's
// gap evidence, since the role service answers that data as an expired gap. A read answer's gap is
// placed in stored order and a retention descriptor goes before the copies above its from, so
// neither waits; a scalar gap whose covered message is passed is reported however its position was
// passed.
func (mb *roleMailbox) waits(e *entry, reach uint64) bool {
	switch {
	case !e.framed():
		return false
	case e.gap == nil:
		return *e.frame.RolePredecessor > reach || e.frame.Sequence <= mb.floor
	case e.gap.RoleGap.Form == native.GapFormRange:
		return false
	default:
		return *e.frame.RolePredecessor > reach && *e.gap.RoleGap.CoveredSeq > reach
	}
}

// roleWait holds the mailbox's next item, whose predecessor is not passed: it reads the gap
// through an ordered read first, and gives the host nothing until that read is done. An answered
// read that brought neither the item nor its gap reads again after Periods.Retry.
func (m *Machine) roleWait(c *contextState, mb *roleMailbox, now time.Time) bool {
	if !mb.reading {
		mb.reading = true
		return true
	}
	m.dropRoleChain(mb)
	mb.read = nil
	m.holdRoleRead(c, mb, now)
	return true
}

// endOfRoleRead takes the end of an answered read whose items are all taken: it ends the read,
// unless the live frame next in line still waits for its predecessor.
func (m *Machine) endOfRoleRead(c *contextState, mb *roleMailbox, now time.Time) bool {
	mb.read = nil
	if i := mb.first(entryLive); i >= 0 {
		if e, reach := mb.buf[i], mb.reach(); !(e.isCopy() && e.frame.Sequence <= reach) && mb.waits(e, reach) {
			m.holdRoleRead(c, mb, now)
			return true
		}
	}
	mb.reading = false
	return true
}

// holdRoleRead counts a complete read that brought neither the item a predecessor names nor its
// gap, and reads again after Periods.Retry.
func (m *Machine) holdRoleRead(c *contextState, mb *roleMailbox, now time.Time) {
	m.count(c, CountPredecessorMissing, mb.subject)
	mb.readHold = true
	m.armTimer(mb.timer(c, TimerRoleRead), now.Add(m.periods.Retry))
}

// dropRoleChain removes the read's items, which its next attempt brings again.
func (m *Machine) dropRoleChain(mb *roleMailbox) {
	for i := 0; i < len(mb.buf); {
		if mb.buf[i].state == entryChained {
			mb.remove(i)
			continue
		}
		i++
	}
}

// giveRole gives entry e to the host: a copy to handle, a gap to record. A refused copy queues its
// refusal receipt behind the receipts before it instead, and stays the mailbox's item, so nothing
// past it goes to the host until that receipt's success.
func (m *Machine) giveRole(c *contextState, mb *roleMailbox, e *entry) {
	if e.newer != nil {
		c.formatWaiting = true
		m.newerFormat(c, e.newer)
		return
	}
	if d := e.refusal; d != nil {
		m.count(c, d.reason, d.detail)
		mb.item = &roleItem{run: mb.run, entry: e}
		mb.queue = append(mb.queue, receipt{seq: e.frame.Sequence, refusal: &native.RoleReceiptRefusal{Reason: d.reason, Detail: d.detail}})
		return
	}
	c.tickets++
	mb.item = &roleItem{ticket: c.tickets, run: mb.run, entry: e}
	if e.copy != nil {
		m.emit(Deliver{Context: c.id, Ticket: c.tickets, Copy: *e.copy})
		return
	}
	m.emit(ReportGap{Context: c.id, Ticket: c.tickets, Gap: *e.gap})
}

// redeliverRole gives the host again the copy or gap it answered wait or error for, under a new
// ticket.
func (m *Machine) redeliverRole(c *contextState, mb *roleMailbox) {
	it := mb.item
	if it == nil || !mb.hostWaiting {
		return
	}
	mb.hostWaiting = false
	c.tickets++
	it.ticket = c.tickets
	if e := it.entry; e.copy != nil {
		m.emit(Deliver{Context: c.id, Ticket: it.ticket, Copy: *e.copy})
	} else {
		m.emit(ReportGap{Context: c.id, Ticket: it.ticket, Gap: *e.gap})
	}
}

// roleHostAnswer takes the host's answer for the mailbox's item. applied or already_applied passes
// a copy as handled and queues its receipt; passes a scalar gap's sequence when its predecessor is
// passed; records a retention descriptor's interval; and restarts the traversal under the new
// identity once the stream_replaced gap is held. None of these moves the committed position. wait
// and error move nothing, and the same item goes to the host again after Periods.Retry.
func (m *Machine) roleHostAnswer(c *contextState, mb *roleMailbox, now time.Time, outcome HostOutcome) {
	it := mb.item
	if it.run != mb.run {
		// Taken before a new epoch or an ended pair: whatever the host did, it moves nothing.
		mb.item, mb.hostWaiting = nil, false
		m.disarmTimer(mb.timer(c, TimerHost))
		return
	}
	if outcome != HostApplied && outcome != HostAlreadyApplied {
		mb.hostWaiting = true
		m.armTimer(mb.timer(c, TimerHost), now.Add(m.periods.Retry))
		return
	}
	mb.item, mb.hostWaiting = nil, false
	m.disarmTimer(mb.timer(c, TimerHost))
	e := it.entry
	reach := mb.reach()
	switch {
	case e.copy != nil:
		mb.head = max(reach, e.frame.Sequence)
		mb.queue = append(mb.queue, receipt{seq: e.frame.Sequence})
	case e.gap.Kind == native.GapKindStreamReplaced:
		m.replaceRole(mb)
	case e.gap.RoleGap.Form == native.GapFormRange:
		mb.record(span{from: *e.gap.RoleGap.From, through: *e.gap.RoleGap.Through})
	case !e.framed():
		mb.head = max(reach, *e.gap.RoleGap.CoveredSeq)
	case *e.frame.RolePredecessor <= reach:
		mb.head = max(reach, e.frame.Sequence)
	}
}

// replaceRole restarts the traversal under the new identity once the host holds its
// stream_replaced gap: the recorded descriptors are digests of the old identity and go, and the
// mailbox reads again from its committed position. The copies above it come again, so the
// receipts queued behind the pending one go with the old traversal.
func (m *Machine) replaceRole(mb *roleMailbox) {
	if mb.replacing == "" {
		return
	}
	mb.stream, mb.replacing = mb.replacing, ""
	mb.spans = nil
	mb.head = mb.committed
	mb.queue = nil
	mb.reading = true
}

// readRoles wants an ordered read of each role mailbox the context holds.
func (m *Machine) readRoles(c *contextState) {
	for _, r := range c.roles {
		if r.ended {
			continue
		}
		for _, mb := range r.mailboxes {
			mb.reading = true
		}
	}
}

// sendRoleRead sends the wanted read's next attempt, after the point the mailbox's stored order is
// passed to. It waits until the context holds the identity the mailbox is bound to, no tail request
// is in progress, and nothing of the mailbox is with the host, so its cursor is where every taken
// item reached.
func (m *Machine) sendRoleRead(c *contextState, mb *roleMailbox, now time.Time) {
	if !mb.reading || mb.read != nil || mb.readHold || mb.role.ended || !c.subscribed || c.held == "" || c.tail != nil ||
		mb.stream != c.held || mb.replacing != "" || mb.item != nil {
		return
	}
	req := native.RoleCatchupRequest{Request: m.newRequestID(), Project: mb.project, Role: mb.role.name, Position: mb.reach()}
	mb.read = &roleRead{id: req.Request, head: req.Position}
	m.emit(SendRoleCatchup{Context: c.id, Request: req})
	m.armTimer(mb.timer(c, TimerRoleRead), now.Add(m.periods.CatchupAnswer))
}

// closeRoleRead ends the pending read's frames: it takes no frame and no answer after this.
func (m *Machine) closeRoleRead(c *contextState, mb *roleMailbox) {
	mb.read.closed = true
	m.disarmTimer(mb.timer(c, TimerRoleRead))
}

// endRoleRead ends the mailbox's read with its items, and wants none.
func (m *Machine) endRoleRead(c *contextState, mb *roleMailbox) {
	m.dropRoleChain(mb)
	mb.read = nil
	mb.reading, mb.readHold = false, false
	m.disarmTimer(mb.timer(c, TimerRoleRead))
}

// roleReadAnswer takes the answer of the mailbox's pending read, which comes after the read's last
// frame. An answer under another identity than the mailbox's waits for a tail answer, and one whose
// last frame the read did not take completes nothing: the next attempt reads from the cursor. Each
// gap of a complete answer, evidence at or below the cursor included, goes among the read's items
// in stored order: a scalar gap before the first item at or above the sequence it covers, a
// retention descriptor before the first item above its From.
func (m *Machine) roleReadAnswer(c *contextState, mb *roleMailbox, now time.Time, ans native.RoleCatchupAnswer) {
	a := mb.read
	m.closeRoleRead(c, mb)
	if ans.MailboxStreamID != mb.stream {
		if c.tail == nil {
			m.sendTail(c, now, tailIdentity)
		}
		return
	}
	if ans.LastSeq != a.head {
		return
	}
	a.done = true
	for _, g := range ans.Gaps {
		var above uint64
		if g.Form == native.GapFormRange {
			above = *g.From
		} else {
			above = *g.CoveredSeq - 1
		}
		rg := g
		e := &entry{state: entryChained, gap: &Gap{Kind: g.Kind, MailboxStreamID: ans.MailboxStreamID, MailboxSubject: mb.subject, RoleGap: &rg}}
		at := len(mb.buf)
		for i, b := range mb.buf {
			if b.state == entryChained && b.framed() && b.frame.Sequence > above {
				at = i
				break
			}
		}
		mb.buf = slices.Insert(mb.buf, at, e)
	}
}

// roleReadFailed takes a role read the driver could not send or that lost its answer: it is
// asked again at retryAt.
func (m *Machine) roleReadFailed(c *contextState, mb *roleMailbox, retryAt time.Time) {
	m.closeRoleRead(c, mb)
	mb.readHold = true
	m.armTimer(mb.timer(c, TimerRoleRead), retryAt)
}

// sendNextReceipt sends the mailbox's next receipt in stored order, once none is pending.
func (m *Machine) sendNextReceipt(c *contextState, mb *roleMailbox, now time.Time) {
	if mb.receipt != nil || len(mb.queue) == 0 || !c.subscribed || mb.role.ended {
		return
	}
	next := mb.queue[0]
	mb.receipt = &next
	mb.queue = mb.queue[1:]
	m.sendReceipt(c, mb, now)
}

// sendReceipt sends the pending receipt, as an attempt of its own. At the session's end the
// connection carries the retirements alone, and the receipt's result stays unknown.
func (m *Machine) sendReceipt(c *contextState, mb *roleMailbox, now time.Time) {
	if m.ending {
		return
	}
	r := mb.receipt
	c.attempts++
	r.attempt, r.state = c.attempts, receiptSent
	m.emit(SendReceipt{Context: c.id, Attempt: r.attempt, Request: mb.receiptRequest(r)})
	m.armTimer(mb.timer(c, TimerReceipt), now.Add(m.periods.RoleAnswer))
}

// receiptAnswer takes the answer to a receipt's attempt: only of the pending receipt, at its
// sequence and at the pair it was sent at, and the first answer of that attempt. success completes
// it, also with a position above its sequence, and the next goes; a refusal receipt's success, the
// role service's word that it stored the dead letter and moved the position past the copy, also
// lets the mailbox go on past its refused copy. retry sends the same receipt again after its
// interval; a refusal ends the pair.
func (m *Machine) receiptAnswer(c *contextState, now time.Time, in ReceiptAnswer) {
	var mb *roleMailbox
	if subject, err := in.Request.MailboxSubject(); err == nil {
		mb = c.roleMailbox(subject)
	}
	if mb == nil || mb.receipt == nil || mb.receipt.state == receiptRetry || in.Attempt != mb.receipt.attempt ||
		!in.Request.Equal(mb.receiptRequest(mb.receipt)) || in.Answer.ReceiptSeq != mb.receipt.seq {
		m.count(c, CountStaleAnswer, "receipt")
		return
	}
	m.disarmTimer(mb.timer(c, TimerReceipt))
	switch in.Answer.Outcome {
	case native.ReceiptOutcomeSuccess:
		done := mb.receipt
		mb.receipt = nil
		mb.committed = max(mb.committed, in.Answer.Position)
		mb.head = max(mb.head, mb.committed)
		if it := mb.item; done.refusal != nil && it != nil && it.refused() && it.entry.frame.Sequence == done.seq {
			mb.item = nil
		}
	case native.ReceiptOutcomeRetry:
		mb.receipt.state = receiptRetry
		m.armTimer(mb.timer(c, TimerReceipt), now.Add(max(m.periods.Retry, retryWait(in.Answer.RetryAfterMs))))
	default:
		m.endRole(c, mb.role, in.Answer.Reason)
	}
}

// readLease reads the role's lease for the mailbox's receipt of unknown result, once connected
// and when no read of it is in flight.
func (m *Machine) readLease(c *contextState, mb *roleMailbox, now time.Time) {
	if !c.subscribed || mb.lease != 0 {
		return
	}
	c.attempts++
	mb.lease = c.attempts
	m.emit(ReadLease{Context: c.id, Attempt: mb.lease, Request: native.RoleLeaseReadRequest{Role: mb.role.name, Project: mb.project}})
	m.armTimer(mb.timer(c, TimerLease), now.Add(m.periods.RoleAnswer))
}

// leaseAnswer takes a lease read's answer: while it names this session as holder at the held
// pair, the receipt of unknown result goes again; any other answer, a vacant lease or no lease
// included, ends the pair.
func (m *Machine) leaseAnswer(c *contextState, now time.Time, in LeaseAnswer) {
	var mb *roleMailbox
	for _, r := range c.roles {
		for _, b := range r.mailboxes {
			if b.lease != 0 && b.lease == in.Attempt {
				mb = b
			}
		}
	}
	if mb == nil {
		m.count(c, CountStaleAnswer, "lease")
		return
	}
	mb.lease = 0
	m.disarmTimer(mb.timer(c, TimerLease))
	rd := in.Read
	if h := rd.Holder; rd.Result == native.LeaseResultLease && h != nil && h.Session == m.session && rd.HolderGeneration == mb.role.generation && rd.HolderEpoch == mb.role.epoch {
		if r := mb.receipt; r != nil && r.state == receiptUnknown {
			m.sendReceipt(c, mb, now)
		}
		return
	}
	kind, holder := string(native.LeaseResultNoLease), ""
	if rd.Result == native.LeaseResultLease {
		kind = "vacant"
		if rd.Holder != nil {
			kind, holder = "held", rd.Holder.Session
		}
	}
	m.endRole(c, mb.role, fmt.Sprintf("lease %s %s.%d.%d", kind, holder, rd.HolderGeneration, rd.HolderEpoch))
}

// endRole ends the held pair: the pending receipt and every receipt queued behind it end, nothing
// is marked handled and no position moves, and the role takes nothing until a claim names a new
// pair.
func (m *Machine) endRole(c *contextState, r *roleState, detail string) {
	m.count(c, CountRoleEnded, detail)
	r.ended = true
	for _, mb := range r.mailboxes {
		m.dropRoleWork(c, mb, "ended")
	}
}

// dropRoleWork drops what the mailbox holds for the pair it held: its buffered frames, its read,
// its receipts and lease read, the host's answer for the item with it, and a refused copy, which
// the next traversal meets again.
func (m *Machine) dropRoleWork(c *contextState, mb *roleMailbox, detail string) {
	for _, e := range mb.buf {
		if e.framed() {
			m.count(c, CountWrongPair, detail)
		}
	}
	mb.buf, mb.frames, mb.bytes = nil, 0, 0
	m.endRoleRead(c, mb)
	mb.receipt, mb.queue, mb.lease = nil, nil, 0
	m.disarmTimer(mb.timer(c, TimerReceipt))
	m.disarmTimer(mb.timer(c, TimerLease))
	mb.run++
	if mb.hostWaiting {
		mb.item, mb.hostWaiting = nil, false
		m.disarmTimer(mb.timer(c, TimerHost))
	}
	if it := mb.item; it != nil && it.refused() {
		mb.item = nil
	}
}

// roleHeld takes a granted claim's answer. At the pair the context holds, the committed positions
// and expiry floors only rise. At another pair, or after the held pair ended, it is a new epoch: it
// inherits no receipt and reads each mailbox again from the handled position the claim names.
// Either way the claim's projects are the mailboxes the role holds: a project it no longer names
// is dropped with its work.
func (m *Machine) roleHeld(c *contextState, h HeldRole) {
	next, err := newRoleState(m.session, h)
	if err != nil {
		m.count(c, CountInvalidRole, err.Error())
		return
	}
	for _, mb := range next.mailboxes {
		if other := m.roleMailboxHolder(mb.subject); other != nil && other != c {
			m.count(c, CountInvalidRole, fmt.Sprintf("context %s holds %s", other.id, mb.subject))
			return
		}
	}
	r := c.role(h.Role)
	if r == nil {
		c.addRole(next)
		for _, mb := range next.mailboxes {
			mb.stream = c.held
			mb.reading = true
		}
		return
	}
	same := !r.ended && r.generation == next.generation && r.epoch == next.epoch
	if !same {
		r.generation, r.epoch, r.ended = next.generation, next.epoch, false
	}
	old := r.mailboxes
	r.mailboxes = nil
	for _, n := range next.mailboxes {
		mb := mailboxIn(old, n.subject)
		switch {
		case mb == nil:
			mb = n
			mb.stream, mb.reading = c.held, true
		case same:
			mb.committed = max(mb.committed, n.committed)
			mb.head = max(mb.head, mb.committed)
			mb.floor = max(mb.floor, n.floor)
		default:
			m.dropRoleWork(c, mb, "epoch")
			mb.committed, mb.head, mb.floor = n.committed, n.committed, n.floor
			mb.reading = true
		}
		mb.role = r
		r.mailboxes = append(r.mailboxes, mb)
	}
	for _, mb := range old {
		if r.mailbox(mb.subject) == nil {
			m.dropRoleWork(c, mb, "scope")
		}
	}
}

// rolesDisconnected drops what went with the connection: each mailbox's buffered frames and read,
// and the pending receipt's answer, whose result is now unknown, and the lease read in flight. The
// item with the host goes on, and so does a refused copy with its refusal receipt.
func (m *Machine) rolesDisconnected(c *contextState) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			for _, e := range mb.buf {
				if e.framed() {
					m.count(c, CountDisconnected, "")
				}
			}
			mb.buf, mb.frames, mb.bytes = nil, 0, 0
			m.endRoleRead(c, mb)
			if rc := mb.receipt; rc != nil {
				rc.state = receiptUnknown
				m.disarmTimer(mb.timer(c, TimerReceipt))
			}
			mb.lease = 0
			m.disarmTimer(mb.timer(c, TimerLease))
		}
	}
}

// rolesReconnected reads the lease for each receipt whose result the lost connection left unknown.
func (m *Machine) rolesReconnected(c *contextState, now time.Time) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			if rc := mb.receipt; rc != nil && rc.state == receiptUnknown {
				m.readLease(c, mb, now)
			}
		}
	}
}

// roleTimerFired takes a role mailbox's timer.
func (m *Machine) roleTimerFired(c *contextState, now time.Time, t Timer) {
	mb := c.roleMailbox(t.Mailbox)
	if mb == nil {
		return
	}
	switch t.Kind {
	case TimerHost:
		m.redeliverRole(c, mb)
	case TimerRoleRead:
		if a := mb.read; a != nil && !a.closed {
			// No answer within R: the attempt is lost with the items it accepted, and the next one
			// starts from the cursor.
			a.closed = true
		}
		mb.readHold = false
	case TimerReceipt:
		switch r := mb.receipt; {
		case r == nil:
		case r.state == receiptSent:
			// No answer: the result is unknown, and a lease read decides it.
			r.state = receiptUnknown
			m.readLease(c, mb, now)
		case r.state == receiptRetry:
			m.sendReceipt(c, mb, now)
		}
	case TimerLease:
		if mb.lease != 0 {
			// A lease read with no answer starts the same recovery again.
			mb.lease = 0
			m.readLease(c, mb, now)
		}
	}
}
