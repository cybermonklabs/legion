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
//   - An ordered role read goes in pages, each request naming where the stored order is passed and
//     the page's bounds (RoleBuffer). The host gets nothing of a page before its answer, which
//     counts the page's frames: a page that lost one gives nothing and is asked for again, and a
//     frame that names an earlier request fills no place in it. The answer places its gap evidence
//     among the page's frames in stored order; the page is then released in that order, the live
//     frames that waited on it after it, and the next page asks from where the stored order is
//     passed then, the page's end once all of it is released. A page frame that cannot be
//     released yet, one whose predecessor's gap evidence the answer left out, stays stored with
//     the frames after it, and a later page brings them again. The read goes on until no live
//     frame waits and the stored order is passed through every frame it discarded or set aside; a
//     page that would ask from where the last one started goes after Periods.Retry.
//   - A mailbox owes one ordered role read from where its stored order is passed at each confirmed
//     live subscription, since live role frames go to that subscription only, and once a tail
//     answer names another identity than its traversal's; and each hold of a mailbox at a pair at
//     which the context did not hold it owes one from the handled position the claim answer names:
//     a session's start, and a RoleHeld at a new pair or with a project the context did not hold.
//     Such a read also goes on until a page asked from the released head brings no frame and ends
//     where it was asked from, so a read that starts at the tail ends on its first answer. Only
//     that page shows the tail: an answer names its own page's end, and a page of gap evidence
//     alone, which brings no frame, can have copies behind it. A hold at the pair the context
//     holds owes none.
//   - A scope change's new context takes a hold of a mailbox that the old, leaving context still
//     holds at once. The old context gives the host nothing new from it and reads it no more, but
//     still reports a replaced stream and sends the receipts it owes; it hands the mailbox over
//     once no copy of it is with the host, that report is saved and each receipt it owes is durable
//     or refused, and only then does the new context read the mailbox or take a new item of it
//     (pumpRoles says what each piece of work waits for). A receipt answered
//     input_claimed counts as refused there: the old context sends it no more, nor the receipts
//     behind it, and the new context's read meets their copies again.
//   - Gap evidence (a role gap frame, a stored gap marker, a role read answer's gap) is reported
//     whatever the position, under its gap digest, once the items before it in stored order are
//     passed or the message it covers is. A recorded scalar gap passes its own sequence, so the
//     item whose predecessor names it follows, with no handled record and no receipt. A recorded
//     retention descriptor (from, through] passes every predecessor in it; it moves no position and
//     sends no receipt, and a replayed or wider one is reported again for the host's record to
//     answer.
//   - Each handled copy queues its receipt; the receipts go in stored order, one at a time. A
//     success completes the pending receipt, a retry sends it again after its interval, and no
//     answer within Periods.RoleAnswer, or a lost connection while the receipt holds no
//     input_claimed answer, leaves its result unknown until a lease read decides: this session at
//     the same pair sends it again, anything else ends the pair with every receipt it holds, as a
//     refusal that ends the hold does.
//   - A copy the host must never see, a family copy of the daemon's agent-input family (which a
//     role mailbox never holds by right), one whose body is no envelope, or one whose source the
//     publisher-source table refuses on the send endpoint's subject the role service wrote as its
//     Envoy-Origin-Subject, takes its place in stored order and queues a refusal receipt in place
//     of the host's handling: a receipt that carries the refusal's reason and detail
//     (native.RoleReceiptRefusal), which goes in stored order with the handled receipts and is
//     answered, retried and recovered as they are. The role service stores its dead letter and
//     moves the project's position past it; only the role service moves a role mailbox's
//     position, so a role copy never goes to catch-up's dead-letter intake. The mailbox gives
//     nothing past the refused copy until that receipt's success, whose position passes it as a
//     handled receipt's success passes its copy, or until a refusal of it that passes the copy.
//   - A receipt's refusal acts by its reason. other_holder and other_pair
//     (native.ReceiptRefusalEndsHold) end the pair with every receipt it holds. input_claimed
//     keeps the receipt pending and sends it again Periods.Retry after each such answer, a lost
//     connection between them included, or at the reconnect once that period ended while the
//     connection was down, and counts each answer with the copy's age from its stored time, which
//     the receipt keeps; the copy is not passed, so nothing past a refused copy goes to the host,
//     and a handled copy's later copies go to the host while their receipts wait behind it.
//     not_owed, or a reason the library does not know, ends that receipt alone and counts it, and
//     the mailbox goes on: a refused copy whose refusal receipt is refused so passes with no host
//     call.
//   - A new epoch inherits no receipt and reads each mailbox again from the position its lease
//     names; a new stream identity is shown as a stream_replaced gap, voids the recorded
//     descriptors, which are digests of the old identity, and reads the mailbox again from its
//     committed position.

// roleState is one role lease a context holds.
type roleState struct {
	name       string
	generation uint64
	epoch      uint64
	// ended says a receipt refusal that ends the hold, or a lease read, ended the held pair: the
	// role takes nothing until a RoleHeld names a new pair.
	ended bool
	left  bool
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
	// read answer's gap placed among the read's frames. liveFrames and liveBytes measure its live
	// frames; the rest of it is the page's.
	frameBuffer
	liveFrames int
	liveBytes  int

	// reading is an ordered read wanted or in progress, read its page in flight, and readHold a
	// page that waits for its timer. owed says the mailbox owes a read that goes on to its tail, a
	// page with no frame that ends where it was asked from: a hold, a confirmed subscription and a
	// tail answer naming another identity each owe one. Every other read is one a waiting or
	// discarded live frame starts. through is the last sequence under stream of a frame the mailbox
	// discarded or set aside, which stays stored, so the read goes on past it. asked says a page of
	// the read went from from, answered that its answer took it, and rested that Periods.Retry
	// passed since it ended.
	reading  bool
	owed     bool
	read     *roleRead
	readHold bool
	// The wire interval can exceed time.Duration; only one bounded arm is converted at a time.
	readWaitMs  uint64
	unavailable bool
	through     uint64
	asked       bool
	from        uint64
	answered    bool
	rested      bool
	// item is the copy or gap with the host, hostWaiting one the host answered wait or error for.
	item        *roleItem
	hostWaiting bool

	// receipt is the receipt sent and not yet completed, queue the receipts behind it in stored
	// order, and lease the attempt of the lease read in flight, 0 for none.
	receipt *receipt
	queue   []receipt
	lease   uint64
	expired bool
}

// span is a recorded retention descriptor's interval (from, through].
type span struct {
	from, through uint64
}

// roleRead is one page of an ordered role read: its request id, its requested position, its chain
// head (from, then its last accepted frame) and how many frames the chain took, whether it takes
// frames still, whether its answer completed it and that answer's last_seq, and whether the reserve
// discarded a live frame while it was in flight.
type roleRead struct {
	id        string
	from      uint64
	head      uint64
	frames    int
	closed    bool
	done      bool
	last      uint64
	discarded bool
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

// roleReadDetail names an ordered role catch-up request in a count's detail, and the details of
// CountBufferOverflow name the bound a role frame found full.
const (
	roleReadDetail    = "role"
	roleReserveDetail = "reserve"
	rolePageDetail    = "page"
)

type receiptState int

const (
	// receiptSent waits for its answer until its timer.
	receiptSent receiptState = iota
	// receiptRetry has a retry answer: the same receipt goes again at its timer.
	receiptRetry
	// receiptUnknown has no answer within Periods.RoleAnswer, or lost its connection while it held
	// no input_claimed answer: a lease read decides it.
	receiptUnknown
	// receiptClaimed has an input_claimed answer: the same receipt goes again at its timer,
	// Periods.Retry after that answer, or at the reconnect once the timer fired while the
	// connection was down. A lost connection keeps the answer and the timer.
	receiptClaimed
)

// receipt is one receipt of a role mailbox: its message's sequence and stored time, the refusal a
// refused copy's receipt carries (nil for a handled copy's), and for the pending one its last
// attempt. The stored time is kept here because the message's frame leaves the buffer once the
// host or a refusal takes it, and an input_claimed answer counts the copy's age from that time.
type receipt struct {
	seq      uint64
	storedAt time.Time
	refusal  *native.RoleReceiptRefusal
	attempt  uint64
	state    receiptState
	handover bool
}

// newRoleState is the state of held role h of session sid, or an error naming what h gets wrong.
// Each of its mailboxes owes the read of a hold.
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
			committed: p.HandledPosition, head: p.HandledPosition, floor: p.ExpiryFloor, owed: true})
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

// roleItemOf is the role mailbox whose item with the host has ticket ticket, also one a claim no
// longer names (released).
func (c *contextState) roleItemOf(ticket uint64) *roleMailbox {
	for _, mb := range c.released {
		if it := mb.item; it != nil && !it.refused() && it.ticket == ticket {
			return mb
		}
	}
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			if it := mb.item; it != nil && !it.refused() && it.ticket == ticket {
				return mb
			}
		}
	}
	return nil
}

// roleMailboxHolder is a context other than c that holds role mailbox subject and that no scope
// change stops, or nil.
func (m *Machine) roleMailboxHolder(c *contextState, subject string) *contextState {
	for _, o := range m.contexts {
		if mb := o.roleMailbox(subject); o != c && mb != nil && !mb.role.left {
			return o
		}
	}
	return nil
}

// quiet says the mailbox's lane is free (hostHeld), it owes no receipt and, once a scope change
// stopped the role, no stream_replaced report: the context has handed the mailbox over.
func (mb *roleMailbox) quiet() bool {
	return !mb.hostHeld() && mb.receipt == nil && len(mb.queue) == 0 && (!mb.role.left || mb.role.ended || mb.replacing == "")
}

// hostHeld says the mailbox's lane is held: a host call of it is outstanding (hostBusy), its item
// waits to go to the host again, or its refused copy waits for its refusal receipt.
func (mb *roleMailbox) hostHeld() bool {
	return mb.item != nil
}

// hostBusy says a host call of the mailbox is outstanding: its copy or gap with the host, unless
// the host answered it wait or error.
func (mb *roleMailbox) hostBusy() bool {
	return mb.item != nil && !mb.item.refused() && !mb.hostWaiting
}

// handingOver says role mailbox subject is still worked by a context other than c, keyed by the
// mailbox across the session: one that a scope change stops has not handed it over, or a host call
// of it, which a claim no longer names, is still out (released). c takes nothing of it and sends
// it no read until then.
func (m *Machine) handingOver(c *contextState, subject string) bool {
	if c.releasedCall(subject) {
		return true
	}
	for _, o := range m.contexts {
		if o != c && o.works(subject) {
			return true
		}
	}
	return false
}

func (c *contextState) works(subject string) bool {
	mb := c.roleMailbox(subject)
	return mb != nil && !mb.quiet() || c.releasedCall(subject)
}

// releasedCall says a host call of role mailbox subject, which a claim no longer names, is still out.
func (c *contextState) releasedCall(subject string) bool {
	return slices.ContainsFunc(c.released, func(mb *roleMailbox) bool { return mb.subject == subject })
}

// handedOver says context o, which a scope change stops, has handed over each role mailbox that
// another context holds, and with all each mailbox o holds or released: none has a host call
// outstanding or an item that waits (quiet), and o owes it no receipt. o retires once the first
// holds, and closes only once the second does, so a later hold of a mailbox o held never meets a
// host call of o's.
func (m *Machine) handedOver(o *contextState, all bool) bool {
	if all && len(o.released) > 0 {
		return false
	}
	for _, r := range o.roles {
		for _, mb := range r.mailboxes {
			if mb.quiet() {
				continue
			}
			if all {
				return false
			}
			for _, c := range m.contexts {
				if c != o && c.roleMailbox(mb.subject) != nil {
					return false
				}
			}
		}
	}
	return true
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

// live says frame f counts against the reserve: every frame but a page's.
func live(f *native.Frame) bool {
	return f.Kind != native.FrameKindCatchup
}

// push appends frame e.
func (mb *roleMailbox) push(e *entry) {
	mb.frameBuffer.push(e)
	if live(&e.frame) {
		mb.liveFrames++
		mb.liveBytes += e.size
	}
}

// remove takes entry i out of the buffer.
func (mb *roleMailbox) remove(i int) {
	if e := mb.buf[i]; e.framed() && live(&e.frame) {
		mb.liveFrames--
		mb.liveBytes -= e.size
	}
	mb.frameBuffer.remove(i)
}

// clear empties the buffer.
func (mb *roleMailbox) clear() {
	mb.buf, mb.frames, mb.bytes, mb.liveFrames, mb.liveBytes = nil, 0, 0, 0, 0
}

// passOver says the mailbox dropped frame f, whose copy stays stored, so its read goes on past f's
// sequence. A frame of another identity than the traversal's names no sequence of it.
func (mb *roleMailbox) passOver(f *native.Frame) {
	if f.MailboxStreamID == mb.stream {
		mb.through = max(mb.through, f.Sequence)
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
	b := &m.roleBuffer
	switch {
	case !live(&f):
		if a := mb.read; a == nil || a.closed || f.CatchupRequestID != a.id {
			m.count(c, CountStaleFrame, f.CatchupRequestID)
			return
		}
		if mb.frames-mb.liveFrames+1 > b.PageFrames || mb.bytes-mb.liveBytes+size > b.PageBytes {
			// The service sent more than the request's bounds: the page is not whole.
			m.count(c, CountBufferOverflow, rolePageDetail)
			mb.passOver(&f)
			m.closeRoleRead(c, mb)
			return
		}
	case mb.reading:
		if mb.liveFrames+1 > b.ReserveFrames || mb.liveBytes+size > b.ReserveBytes {
			m.count(c, CountBufferOverflow, roleReserveDetail)
			mb.passOver(&f)
			if a := mb.read; a != nil {
				a.discarded = true
			}
			return
		}
	case mb.frames+1 > b.Frames || mb.bytes+size > b.Bytes:
		m.roleOverflow(c, mb, &f)
		return
	}
	c.arrivals++
	e.arrived = c.arrivals
	mb.push(e)
}

// roleOverflow discards the live buffer of a mailbox that reads nothing, which frame f would take
// past its capacity, with f, and reads the mailbox past each of them, since each stays stored.
func (m *Machine) roleOverflow(c *contextState, mb *roleMailbox, f *native.Frame) {
	for _, e := range mb.buf {
		if e.framed() {
			m.count(c, CountBufferOverflow, "")
			mb.passOver(&e.frame)
		}
	}
	m.count(c, CountBufferOverflow, "")
	mb.passOver(f)
	mb.clear()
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
			if mb.stream != "" && mb.stream != id && mb.role.left && mb.quiet() {
				// Its next hold binds it (holdAgain).
				continue
			}
			m.bindRole(c, mb, id)
		}
	}
}

// bindRole binds the mailbox to identity id, which the context holds. A mailbox bound to another one
// owes the stream_replaced gap that names id, and a read.
func (m *Machine) bindRole(c *contextState, mb *roleMailbox, id string) {
	switch mb.stream {
	case "":
		mb.stream = id
	case id:
		mb.replacing = ""
	default:
		// The read in progress counts in the replaced stream's sequences, so it ends here, and so does a
		// refused copy with the refusal receipt it queued: the restarted traversal meets the copy again,
		// and its receipt then names it by its sequence under the new identity. The mailbox owes a read
		// whichever identity holds in the end: its own stream still stores the frames dropped at a tail
		// answer and those of the page that ends here.
		m.endRoleRead(c, mb)
		mb.owed = true
		if it := mb.item; it != nil && it.refused() {
			mb.item = nil
			if n := len(mb.queue); n > 0 && mb.queue[n-1].refusal != nil {
				mb.queue = mb.queue[:n-1]
			}
		}
		mb.replacing = id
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
	a.frames++
	return true
}

// pumpRoles moves each role mailbox as far as its state allows. What waits for the other contexts of
// the session that work the mailbox differs by what it does:
//   - a host call waits for an open one, in any context (roleCallOpen): a copy or gap the host put
//     off, and the stream_replaced gap the mailbox owes;
//   - a new item and a read wait for the handover (handingOver);
//   - a receipt waits for none, since its own pair and its handover deadline bound it.
//
// A role that a scope change stopped takes nothing new and reads nothing.
func (m *Machine) pumpRoles(c *contextState, now time.Time) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			m.redeliverRole(c, mb)
			m.reportReplaced(c, mb)
			if mb.expired {
				m.abandonRole(c, mb)
			}
			if !r.left && !m.handingOver(c, mb.subject) {
				m.workRole(c, mb, now)
			}
			m.sendNextReceipt(c, mb, now)
		}
	}
	if !c.leaving() {
		c.roles = slices.DeleteFunc(c.roles, func(r *roleState) bool {
			// A hold at the same pair goes on waiting out an interval an unavailable answer named.
			if !r.left || slices.ContainsFunc(r.mailboxes, func(mb *roleMailbox) bool { return !mb.quiet() || mb.unavailable }) {
				return false
			}
			for _, mb := range r.mailboxes {
				m.endRoleRead(c, mb)
				m.disarmTimer(mb.timer(c, TimerHandover))
			}
			return true
		})
	}
}

// workRole takes the mailbox's work until the host has an item of it, then sends the read it owes.
func (m *Machine) workRole(c *contextState, mb *roleMailbox, now time.Time) {
	for !c.formatWaiting && c.lossCheck == lossChecked {
		m.routeRole(c, mb, now)
		if !m.nextRole(c, mb) {
			break
		}
	}
	if !c.formatWaiting && c.lossCheck == lossChecked {
		m.sendRoleRead(c, mb, now)
	}
}

// reportReplaced gives the host the stream_replaced gap the mailbox owes.
func (m *Machine) reportReplaced(c *contextState, mb *roleMailbox) {
	if mb.replacing == "" || mb.role.ended || mb.hostHeld() || m.roleCallOpen(mb.subject) || c.lossCheck != lossChecked || c.formatWaiting && !mb.role.left {
		return
	}
	m.callRole(c, mb, &roleItem{run: mb.run, entry: &entry{gap: &Gap{Kind: native.GapKindStreamReplaced, MailboxStreamID: mb.replacing, MailboxSubject: mb.subject}}})
}

// roleCallOpen says the session has a host call of role mailbox subject outstanding, in any
// context, one that a claim no longer names included (released): Host takes one at a time for each
// role mailbox.
func (m *Machine) roleCallOpen(subject string) bool {
	for _, o := range m.contexts {
		if mb := o.roleMailbox(subject); mb != nil && mb.hostBusy() || o.releasedCall(subject) {
			return true
		}
	}
	return false
}

// callRole gives the host the item's copy or gap under a new ticket, only when the end's gate lets
// the call go.
func (m *Machine) callRole(c *contextState, mb *roleMailbox, it *roleItem) {
	e := it.entry
	m.hostCall(func(t uint64) Effect {
		if e.copy != nil {
			return Deliver{Context: c.id, Ticket: t, Copy: *e.copy}
		}
		return ReportGap{Context: c.id, Ticket: t, Gap: *e.gap}
	}, func(t uint64) {
		it.ticket = t
		mb.item, mb.hostWaiting = it, false
	})
}

// nextRole takes one step of the mailbox's work, and says whether it took one: the items of the page
// whose answer placed its gap evidence among them; the live frames, once a page of the read in
// progress was answered; and the end of a read that is not owed (owed), on which no live frame waits
// and whose stored order is passed through every frame it discarded or set aside.
func (m *Machine) nextRole(c *contextState, mb *roleMailbox) bool {
	if mb.role.ended || mb.hostHeld() || mb.replacing != "" {
		return false
	}
	if a := mb.read; a != nil {
		switch {
		case a.done:
			return m.nextOfPage(c, mb)
		case a.closed:
			// A page that ended without its answer gives the host none of its frames.
			m.setAsidePage(mb)
			mb.read = nil
			return true
		}
		// The answer can name gap evidence below the page's first copy, even one whose predecessor
		// is passed, so nothing of the page goes to the host before it.
		return false
	}
	if mb.reading && !mb.answered {
		// Until a page of the read is answered, an answer's gap evidence at or below its position
		// can still belong below a live frame.
		return false
	}
	if i := mb.first(entryLive); i >= 0 {
		e := mb.buf[i]
		reach := mb.reach()
		switch {
		case e.isCopy() && e.frame.Sequence <= reach:
			// At or behind the committed position, or a copy this traversal already handled.
			mb.remove(i)
			m.count(c, CountDuplicate, "")
		case !mb.waits(e, reach):
			if c.holdsForSource(e) {
				return false
			}
			mb.remove(i)
			m.giveRole(c, mb, e)
		case !mb.reading:
			mb.reading = true
		default:
			return false
		}
		return true
	}
	if mb.reading && !mb.owed && mb.reach() >= mb.through {
		m.endRoleRead(c, mb)
		return true
	}
	return false
}

// nextOfPage takes the answered page's next item in stored order. A frame that waits for a
// predecessor the answer brought no gap evidence for cannot be released yet: it and the page's
// frames after it stay stored, and a later page brings them again.
func (m *Machine) nextOfPage(c *contextState, mb *roleMailbox) bool {
	i := mb.first(entryChained)
	if i < 0 {
		if a := mb.read; mb.reach() >= a.head {
			// The whole page is released, so the stored order is passed to the end of the range the
			// page read, which its last frame can lie below. A gap frame that waited for no
			// predecessor passes nothing, and holds the order below itself.
			mb.head = max(mb.reach(), a.last)
		}
		mb.read = nil
		return true
	}
	e := mb.buf[i]
	reach := mb.reach()
	switch {
	case e.isCopy() && e.frame.Sequence <= reach:
		mb.remove(i)
		m.count(c, CountDuplicate, "")
	case mb.waits(e, reach):
		m.setAsidePage(mb)
		mb.read = nil
	case c.holdsForSource(e):
		return false
	default:
		mb.remove(i)
		m.giveRole(c, mb, e)
	}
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

// setAsidePage drops the page's items; each of its frames stays stored, so the read goes on past
// it.
func (m *Machine) setAsidePage(mb *roleMailbox) {
	for _, e := range mb.buf {
		if e.framed() && !live(&e.frame) {
			mb.passOver(&e.frame)
		}
	}
	m.dropRoleChain(mb)
}

// dropRoleChain removes the page's items: its frames, and the gaps its answer placed among them.
func (m *Machine) dropRoleChain(mb *roleMailbox) {
	for i := 0; i < len(mb.buf); {
		if e := mb.buf[i]; e.state == entryChained || (e.framed() && !live(&e.frame)) {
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
		mb.owe(receipt{seq: e.frame.Sequence, storedAt: e.frame.StoredAt(), refusal: &native.RoleReceiptRefusal{Reason: d.reason, Detail: d.detail}})
		return
	}
	m.callRole(c, mb, &roleItem{run: mb.run, entry: e})
}

// redeliverRole gives the host again the copy or gap it answered wait or error for, once its retry
// time has come and no other context's call is open.
func (m *Machine) redeliverRole(c *contextState, mb *roleMailbox) {
	it := mb.item
	if _, armed := m.armed[mb.timer(c, TimerHost)]; c.lossCheck != lossChecked || it == nil || !mb.hostWaiting || armed || c.holdsForSource(it.entry) || m.roleCallOpen(mb.subject) {
		return
	}
	m.callRole(c, mb, it)
}

// roleHostAnswer takes the host's answer for the mailbox's item. applied or already_applied passes
// a copy as handled and queues its receipt; passes a scalar gap's sequence when its predecessor is
// passed; records a retention descriptor's interval; and restarts the traversal under the identity
// a stream_replaced gap names (replaceRole). None of these moves the committed position. wait
// and error move nothing, and the same item goes to the host again after Periods.Retry, except for
// a role a scope change stopped, whose mailbox the next hold reads again.
func (m *Machine) roleHostAnswer(c *contextState, mb *roleMailbox, now time.Time, outcome HostOutcome) {
	it := mb.item
	if it.run != mb.run {
		// Taken before a new epoch or an ended pair: whatever the host did, it moves nothing.
		mb.item, mb.hostWaiting = nil, false
		m.disarmTimer(mb.timer(c, TimerHost))
		return
	}
	if e := it.entry; outcome == HostUnopened && e.copy != nil {
		mb.hostWaiting = false
		m.disarmTimer(mb.timer(c, TimerHost))
		if mb.replacing != "" {
			mb.item = nil
			return
		}
		it.ticket, e.refusal = 0, &deadLetter{reason: native.UnopenedReason}
		mb.owe(receipt{seq: e.frame.Sequence, storedAt: e.frame.StoredAt(), refusal: &native.RoleReceiptRefusal{Reason: native.UnopenedReason}})
		return
	}
	if outcome != HostApplied && outcome != HostAlreadyApplied {
		mb.hostWaiting = true
		if !m.releaseWaitingRole(c, mb) {
			m.armTimer(mb.timer(c, TimerHost), now.Add(m.periods.Retry))
		}
		return
	}
	mb.item, mb.hostWaiting = nil, false
	m.disarmTimer(mb.timer(c, TimerHost))
	e := it.entry
	reach := mb.reach()
	switch {
	case e.copy != nil:
		mb.head = max(reach, e.frame.Sequence)
		mb.owe(receipt{seq: e.frame.Sequence, storedAt: e.frame.StoredAt()})
	case e.gap.Kind == native.GapKindStreamReplaced:
		m.replaceRole(mb, e.gap.MailboxStreamID)
	case e.gap.RoleGap.Form == native.GapFormRange:
		mb.record(span{from: *e.gap.RoleGap.From, through: *e.gap.RoleGap.Through})
	case !e.framed():
		mb.head = max(reach, *e.gap.RoleGap.CoveredSeq)
	case *e.frame.RolePredecessor <= reach:
		mb.head = max(reach, e.frame.Sequence)
	}
}

func (m *Machine) releaseWaitingRole(c *contextState, mb *roleMailbox) bool {
	if !mb.role.left || !mb.hostWaiting {
		return false
	}
	if g := mb.item.entry.gap; g != nil && g.Kind == native.GapKindStreamReplaced {
		return false
	}
	mb.item, mb.hostWaiting = nil, false
	m.disarmTimer(mb.timer(c, TimerHost))
	return true
}

// roleCallReturned gives each other context that has role mailbox mb its turn once the host call of
// it in context c has returned, before c's own next call. The turns go round by context id, so an
// item the host keeps putting off holds back no other context's call. A mailbox that a claim no
// longer names leaves c with its last call.
func (m *Machine) roleCallReturned(c *contextState, mb *roleMailbox, now time.Time) {
	c.released = slices.DeleteFunc(c.released, func(r *roleMailbox) bool { return r == mb })
	if m.ending {
		return
	}
	ids := slices.Sorted(maps.Keys(m.contexts))
	at := slices.Index(ids, c.id)
	for _, id := range slices.Concat(ids[at+1:], ids[:at]) {
		if o := m.contexts[id]; o.roleMailbox(mb.subject) != nil {
			m.pumpRoles(o, now)
		}
	}
}

// replaceRole restarts the traversal under identity id once the host holds the stream_replaced gap
// that names it: the recorded descriptors and the frames passed over are of the old identity and
// go, and the read the mailbox owes since a tail answer named id starts from its committed
// position. The copies above it come again, so the receipts queued behind the pending one go with
// the old traversal. Where a tail answer named another identity while the host held the gap, the
// answer moves nothing: that identity's own gap goes to the host next.
func (m *Machine) replaceRole(mb *roleMailbox, id string) {
	if mb.replacing != id {
		return
	}
	mb.stream, mb.replacing = id, ""
	mb.spans = nil
	mb.head = mb.committed
	mb.through = 0
	mb.queue = nil
}

// readRoles takes a tail answer that names the identity, whatever the request's purpose: each role
// mailbox that owes a read (owed) wants it now, so the first such answer since the live
// subscription was confirmed starts the one the connection owes, and no later answer starts
// another once that is paid. Live role frames go to the confirmed subscription only, so each held
// mailbox reads what it missed; a challenge before that answer leaves the read owed.
func (m *Machine) readRoles(c *contextState) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			mb.reading = mb.reading || mb.owed
		}
	}
}

// sendRoleRead sends the read's next page, from where the mailbox's stored order is passed. It
// waits until the context holds the identity the mailbox is bound to, no tail request is in
// progress, and nothing of the mailbox is with the host, so the position is where every taken item
// reached. A page that would ask from where the read's last page started goes Periods.Retry after
// that one ended. The live frames past the reserve go first, the latest first, which leaves the
// page the room its bounds name.
func (m *Machine) sendRoleRead(c *contextState, mb *roleMailbox, now time.Time) {
	if !mb.reading || mb.read != nil || mb.readHold || mb.role.ended || !c.subscribed || c.held == "" || c.tail != nil ||
		mb.stream != c.held || mb.replacing != "" || mb.hostHeld() {
		return
	}
	from := mb.reach()
	if mb.asked && from == mb.from && !mb.rested {
		if mb.answered {
			m.count(c, CountPredecessorMissing, mb.subject)
		}
		mb.readHold = true
		m.armTimer(mb.timer(c, TimerRoleRead), now.Add(m.periods.Retry))
		return
	}
	m.keepReserve(c, mb)
	b := &m.roleBuffer
	req := native.RoleCatchupRequest{Request: m.newRequestID(), Project: mb.project, Role: mb.role.name, Position: from, MaxFrames: b.PageFrames, MaxBytes: int64(b.PageBytes)}
	mb.read = &roleRead{id: req.Request, from: from, head: from}
	mb.asked, mb.from, mb.answered, mb.rested = true, from, false, false
	m.emit(SendRoleCatchup{Context: c.id, Request: req})
	m.armTimer(mb.timer(c, TimerRoleRead), now.Add(m.periods.CatchupAnswer))
}

// keepReserve discards the latest live frames until those left fit the reserve, the room a page
// in flight leaves them. Each stays stored, so the read goes on past it.
func (m *Machine) keepReserve(c *contextState, mb *roleMailbox) {
	b := &m.roleBuffer
	for i := len(mb.buf) - 1; i >= 0 && (mb.liveFrames > b.ReserveFrames || mb.liveBytes > b.ReserveBytes); i-- {
		if e := mb.buf[i]; e.framed() && live(&e.frame) {
			m.count(c, CountBufferOverflow, roleReserveDetail)
			mb.passOver(&e.frame)
			mb.remove(i)
		}
	}
}

// closeRoleRead ends the pending page's frames: it takes no frame and no answer after this.
func (m *Machine) closeRoleRead(c *contextState, mb *roleMailbox) {
	mb.read.closed = true
	m.disarmTimer(mb.timer(c, TimerRoleRead))
}

// endRoleRead ends the mailbox's read with its items, and wants none.
func (m *Machine) endRoleRead(c *contextState, mb *roleMailbox) {
	m.dropRoleChain(mb)
	mb.read = nil
	mb.reading, mb.readHold, mb.asked, mb.answered, mb.rested = false, false, false, false, false
	mb.readWaitMs = 0
	mb.unavailable = false
	m.disarmTimer(mb.timer(c, TimerRoleRead))
}

// haltRoleRead ends the mailbox's read as endRoleRead does, but leaves an interval that an
// unavailable answer named running, so the next read waits for it.
func (m *Machine) haltRoleRead(c *contextState, mb *roleMailbox) {
	if !mb.unavailable {
		m.endRoleRead(c, mb)
		return
	}
	m.dropRoleChain(mb)
	mb.read = nil
	mb.reading, mb.asked, mb.answered, mb.rested = false, false, false, false
}

// whole says every frame that the page's answer ans counts arrived in the page's chain. The chain
// breaks at a frame lost below one that arrived, and the count shows one lost after them, or every
// frame. The answer's own gaps have no frame, so they say nothing of a page that is not whole.
func (a *roleRead) whole(ans native.RoleCatchupAnswer) bool {
	return a.frames == ans.Frames
}

// roleReadAnswer takes the answer of the mailbox's pending page, which comes after the page's last
// frame. An answer under another identity than the mailbox's waits for a tail answer, and one whose
// page is not whole completes nothing: the page gives the host nothing, no gap of the answer
// either, and the next page reads from the position. Each gap of a complete answer, evidence at or
// below the position included, goes among the page's items in stored order: a scalar gap before the
// first item at or above the sequence it covers, a retention descriptor before the first item above
// its From.
func (m *Machine) roleReadAnswer(c *contextState, mb *roleMailbox, now time.Time, ans native.RoleCatchupAnswer) {
	if ans.Outcome == "unavailable" {
		m.closeRoleRead(c, mb)
		mb.readHold = true
		mb.unavailable = true
		mb.readWaitMs = ans.RetryAfterMs
		if ans.RetryAfterMs <= uint64(m.periods.Retry/time.Millisecond) {
			mb.readWaitMs = 0
			m.armTimer(mb.timer(c, TimerRoleRead), now.Add(m.periods.Retry))
		} else {
			m.armRoleReadWait(c, mb, now)
		}
		return
	}
	a := mb.read
	m.closeRoleRead(c, mb)
	if ans.MailboxStreamID != mb.stream {
		if c.tail == nil {
			m.sendTail(c, now, tailIdentity)
		}
		return
	}
	if !a.whole(ans) {
		return
	}
	a.done, a.last = true, ans.LastSeq
	mb.answered = true
	if ans.Frames == 0 && ans.LastSeq == a.from {
		// A page asked from the released head that brings no frame and ends there has reached the
		// tail: no copy is stored above it, and the read the mailbox owes is paid.
		mb.owed = false
		if !a.discarded {
			// None of the frames passed over before the page was asked stays stored either.
			mb.through = 0
		}
	}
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

// roleReadFailed takes a page the driver could not send or that no responder took: the read asks
// again at retryAt.
func (m *Machine) roleReadFailed(c *contextState, mb *roleMailbox, retryAt time.Time) {
	m.closeRoleRead(c, mb)
	mb.readHold = true
	m.armTimer(mb.timer(c, TimerRoleRead), retryAt)
}

func (m *Machine) armRoleReadWait(c *contextState, mb *roleMailbox, now time.Time) {
	arm := retryWait(mb.readWaitMs)
	mb.readWaitMs -= uint64(arm / time.Millisecond)
	m.armTimer(mb.timer(c, TimerRoleRead), now.Add(arm))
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
	m.attempts++
	r.attempt, r.state = m.attempts, receiptSent
	m.emit(SendReceipt{Context: c.id, Attempt: r.attempt, Request: mb.receiptRequest(r)})
	m.armTimer(mb.timer(c, TimerReceipt), now.Add(m.periods.RoleAnswer))
}

// receiptAnswer takes the answer to a receipt's attempt: only of the pending receipt, at its
// sequence and at the pair it was sent at, and the first answer of that attempt. success completes
// it, also with a position above its sequence, and the next goes; a refusal receipt's success, the
// role service's word that it stored the dead letter and moved the position past the copy, also
// lets the mailbox go on past its refused copy. retry sends the same receipt again after its
// interval; a refusal acts by its reason (receiptRefused).
func (m *Machine) receiptAnswer(c *contextState, now time.Time, in ReceiptAnswer) {
	var mb *roleMailbox
	if subject, err := in.Request.MailboxSubject(); err == nil {
		mb = c.roleMailbox(subject)
	}
	if mb == nil || mb.receipt == nil || mb.receipt.state == receiptRetry || mb.receipt.state == receiptClaimed || in.Attempt != mb.receipt.attempt ||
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
		if mb.refusedCopyOf(done) {
			mb.item = nil
		}
	case native.ReceiptOutcomeRetry:
		mb.receipt.state = receiptRetry
		m.armTimer(mb.timer(c, TimerReceipt), now.Add(max(m.periods.Retry, retryWait(in.Answer.RetryAfterMs))))
	default:
		m.receiptRefused(c, mb, now, in.Answer.Reason)
	}
}

// receiptRefused takes the refusal of the mailbox's pending receipt for reason. Only other_holder
// and other_pair say that the hold is no longer this client's, and end the pair. input_claimed
// keeps the receipt pending, to go again after Periods.Retry, and never passes its copy; a context
// a scope change stops counts it as refused instead, and drops its traversal (dropRun) so that it
// can hand the mailbox over. not_owed, or a reason the library does not know, ends that receipt
// alone: a refused copy whose refusal receipt it ends passes with no host call.
func (m *Machine) receiptRefused(c *contextState, mb *roleMailbox, now time.Time, reason string) {
	r := mb.receipt
	switch {
	case native.ReceiptRefusalEndsHold(reason):
		m.endRole(c, mb.role, reason)
	case reason == native.ReceiptRefusalInputClaimed:
		m.count(c, CountInputClaimed, fmt.Sprintf("%s %d age %s", mb.subject, r.seq, now.Sub(r.storedAt)))
		if mb.role.left {
			m.dropRun(c, mb)
			return
		}
		r.state = receiptClaimed
		m.armTimer(mb.timer(c, TimerReceipt), now.Add(m.periods.Retry))
	default:
		m.count(c, reason, fmt.Sprintf("%s %d", mb.subject, r.seq))
		mb.receipt = nil
		if mb.refusedCopyOf(r) {
			mb.item = nil
			mb.head = max(mb.reach(), r.seq)
		}
	}
}

// refusedCopyOf says the mailbox's item is the refused copy whose refusal receipt is r.
func (mb *roleMailbox) refusedCopyOf(r *receipt) bool {
	it := mb.item
	return r.refusal != nil && it != nil && it.refused() && it.entry.frame.Sequence == r.seq
}

// stopRoles takes the scope change that stops context c: each role takes nothing more, an item that
// waits to go to the host again is released, and a pending receipt that waits to go again after an
// input_claimed answer counts as refused, with its traversal dropped (dropRun), so c sends it no
// more and can hand the mailbox over.
func (m *Machine) stopRoles(c *contextState, now time.Time) {
	for _, r := range c.roles {
		if r.left {
			continue
		}
		r.left = true
		for _, mb := range r.mailboxes {
			m.releaseWaitingRole(c, mb)
			if rc := mb.receipt; rc != nil && rc.state == receiptClaimed {
				m.dropRun(c, mb)
			}
			m.handOverRole(c, mb, now)
		}
	}
}

// readLease reads the role's lease for the mailbox's receipt of unknown result, once connected
// and when no read of it is in flight.
func (m *Machine) readLease(c *contextState, mb *roleMailbox, now time.Time) {
	if !c.subscribed || mb.lease != 0 {
		return
	}
	m.attempts++
	mb.lease = m.attempts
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
		m.dropRoleWork(c, mb, CountWrongPair, "ended")
	}
}

// dropRoleWork drops what the mailbox holds for the traversal in progress: its buffered frames, each
// counted under reason and detail, its read with the frames it passed over, the read it owes, and
// its traversal (dropRun).
func (m *Machine) dropRoleWork(c *contextState, mb *roleMailbox, reason, detail string) {
	m.dropRoleFrames(c, mb, reason, detail)
	m.endRoleRead(c, mb)
	mb.through, mb.owed = 0, false
	m.dropRun(c, mb)
}

func (m *Machine) dropRoleFrames(c *contextState, mb *roleMailbox, reason, detail string) {
	for _, e := range mb.buf {
		if e.framed() {
			m.count(c, reason, detail)
		}
	}
	mb.clear()
}

// dropRun ends the mailbox's traversal: its receipts and lease read, the host's answer for the
// item with it, and a refused copy, which the next traversal meets again.
func (m *Machine) dropRun(c *contextState, mb *roleMailbox) {
	m.abandonRole(c, mb)
	m.disarmTimer(mb.timer(c, TimerHandover))
	mb.run++
	if mb.hostWaiting {
		mb.item, mb.hostWaiting = nil, false
		m.disarmTimer(mb.timer(c, TimerHost))
	}
}

// holdOf is the state of held role h as context id takes it, or why it takes none: the context
// takes no hold (refusal), h names no role mailbox of this session (newRoleState), or another
// context that no scope change stops holds one of its mailboxes.
func (m *Machine) holdOf(id string, h HeldRole) (*roleState, error) {
	if c := m.contexts[id]; c == nil || c.returning == nil || m.ending {
		if err := m.refusal(id); err != nil {
			return nil, err
		}
	}
	next, err := newRoleState(m.session, h)
	if err != nil {
		return nil, fmt.Errorf("nativeclient: %w", err)
	}
	for _, mb := range next.mailboxes {
		if other := m.roleMailboxHolder(m.contexts[id], mb.subject); other != nil {
			return nil, fmt.Errorf("nativeclient: context %s holds %s", other.id, mb.subject)
		}
	}
	return next, nil
}

// roleHeld takes a granted claim's answer, unless holdOf refuses it. At the pair the context holds,
// the committed positions and expiry floors only rise, and a mailbox the context holds owes no
// read. At another pair, or after the held pair ended, it is a new epoch: it inherits no receipt
// and owes a read of each mailbox from the handled position the claim names, and so does a mailbox
// the context did not hold. Either way the claim's projects are the mailboxes the role holds: a
// project it no longer names is dropped with its work. A mailbox that a scope change's old context
// still holds is taken at once and waits for that context's handover.
func (m *Machine) roleHeld(c *contextState, h HeldRole) {
	next, err := m.holdOf(c.id, h)
	if err != nil {
		m.count(c, CountInvalidRole, err.Error())
		return
	}
	for _, id := range slices.Sorted(maps.Keys(m.contexts)) {
		o := m.contexts[id]
		if o == c {
			continue
		}
		if r := o.role(h.Role); r != nil && r.olderThan(next) {
			for _, mb := range r.mailboxes {
				m.dropRun(o, mb)
			}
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
	left := r.left
	r.left = false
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
		case left:
			m.holdAgain(c, mb, n, same)
			mb = n
		case same:
			mb.committed = max(mb.committed, n.committed)
			mb.head = max(mb.head, mb.committed)
			mb.floor = max(mb.floor, n.floor)
		default:
			m.dropRoleWork(c, mb, CountWrongPair, "epoch")
			mb.committed, mb.head, mb.floor = n.committed, n.committed, n.floor
			mb.reading, mb.owed = true, true
		}
		mb.role = r
		r.mailboxes = append(r.mailboxes, mb)
	}
	for _, mb := range old {
		if r.mailbox(mb.subject) == nil {
			m.dropRoleWork(c, mb, CountWrongPair, "scope")
			if mb.hostBusy() {
				c.released = append(c.released, mb)
			}
		}
	}
}

// rolesDisconnected drops what went with the connection: each mailbox's buffered frames, which stay
// stored, so its next read goes on past them, and its requests (settleRoles). The item with the host
// goes on, and so does a refused copy with its refusal receipt.
func (m *Machine) rolesDisconnected(c *contextState) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			for _, e := range mb.buf {
				if e.framed() {
					m.count(c, CountDisconnected, "")
					mb.passOver(&e.frame)
				}
			}
			mb.clear()
		}
	}
	m.settleRoles(c)
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			if r.left && !m.ending {
				m.expireRole(c, mb)
			}
		}
	}
}

// settleRoles ends the requests of the context's roles, whose answers count no more once its
// connection is lost or it starts again: each read and lease read, and the pending receipt, whose
// result is then unknown until the next subscription's lease read decides it, unless it holds an
// input_claimed answer, which it keeps with its retry timer. An open host call, the receipts owed
// and their handover deadline stay.
func (m *Machine) settleRoles(c *contextState) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			m.haltRoleRead(c, mb)
			if rc := mb.receipt; rc != nil && rc.state != receiptClaimed {
				rc.state, rc.attempt = receiptUnknown, 0
				m.disarmTimer(mb.timer(c, TimerReceipt))
			}
			mb.lease = 0
			m.disarmTimer(mb.timer(c, TimerLease))
		}
	}
}

// rolesReconnected owes each mailbox a read to its tail, which brings what it missed (readRoles),
// reads the lease for each receipt whose result settleRoles left unknown, and sends each receipt
// answered input_claimed whose retry timer fired while the context was not subscribed.
func (m *Machine) rolesReconnected(c *contextState, now time.Time) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			mb.owed = true
			switch rc := mb.receipt; {
			case rc == nil:
			case rc.state == receiptUnknown:
				m.readLease(c, mb, now)
			case rc.state == receiptClaimed:
				if _, armed := m.armed[mb.timer(c, TimerReceipt)]; !armed {
					m.sendReceipt(c, mb, now)
				}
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
	case TimerRoleRead:
		if mb.readHold && mb.readWaitMs != 0 {
			m.armRoleReadWait(c, mb, now)
			return
		}
		if a := mb.read; a != nil && !a.closed {
			// No answer within R: the page is lost with the frames it accepted.
			a.closed = true
		} else if mb.readHold {
			mb.rested = true
		}
		mb.readHold = false
		mb.unavailable = false
	case TimerReceipt:
		switch r := mb.receipt; {
		case r == nil:
		case r.state == receiptSent:
			// No answer: the result is unknown, and a lease read decides it.
			r.state = receiptUnknown
			m.readLease(c, mb, now)
		case (r.state == receiptRetry || r.state == receiptClaimed) && c.subscribed:
			m.sendReceipt(c, mb, now)
		}
	case TimerLease:
		if mb.lease != 0 {
			// A lease read with no answer starts the same recovery again.
			mb.lease = 0
			m.readLease(c, mb, now)
		}
	case TimerHandover:
		m.expireRole(c, mb)
	}
}

func (r *roleState) olderThan(next *roleState) bool {
	return r.generation < next.generation || r.generation == next.generation && r.epoch < next.epoch
}

func (mb *roleMailbox) owe(r receipt) {
	r.handover = mb.role.left
	mb.queue = append(mb.queue, r)
}

func (mb *roleMailbox) owesHandover() bool {
	return mb.receipt != nil && mb.receipt.handover || slices.ContainsFunc(mb.queue, func(r receipt) bool { return r.handover })
}

func (m *Machine) handOverRole(c *contextState, mb *roleMailbox, now time.Time) {
	deadline := mb.timer(c, TimerHandover)
	_, armed := m.armed[deadline]
	armed = armed && mb.owesHandover()
	if mb.receipt != nil {
		mb.receipt.handover = true
	}
	for i := range mb.queue {
		mb.queue[i].handover = true
	}
	switch {
	case !c.subscribed:
		m.expireRole(c, mb)
	case !armed && !mb.quiet():
		m.armTimer(deadline, now.Add(2*m.periods.Heartbeat))
	}
}

func (m *Machine) expireRole(c *contextState, mb *roleMailbox) {
	m.disarmTimer(mb.timer(c, TimerHandover))
	if mb.role.left {
		mb.expired = true
		m.abandonRole(c, mb)
	} else if mb.owesHandover() {
		m.restartRole(c, mb)
	}
}

func (m *Machine) abandonRole(c *contextState, mb *roleMailbox) {
	mb.receipt, mb.queue, mb.lease = nil, nil, 0
	m.disarmTimer(mb.timer(c, TimerReceipt))
	m.disarmTimer(mb.timer(c, TimerLease))
	if it := mb.item; it != nil && it.refused() {
		mb.item = nil
	}
}

// restartRole reads the mailbox again from its committed position, since the receipts it gave up at
// the handover deadline committed nothing. The pair is the same, so an interval an unavailable answer
// named goes on.
func (m *Machine) restartRole(c *contextState, mb *roleMailbox) {
	m.dropRoleFrames(c, mb, CountStaleFrame, "handover")
	m.haltRoleRead(c, mb)
	m.dropRun(c, mb)
	mb.head, mb.through = mb.committed, 0
	mb.reading, mb.owed = true, true
}

// holdAgain gives n, the mailbox of a new hold, what goes on from mb, which the context gave up at a
// scope change; everything else starts as at a first hold. These go on:
//   - an open host call, whose answer still has to find it;
//   - a refused copy whose refusal receipt is owed, or a read brings the copy to the host again;
//   - the receipts at the same pair, which the role service still expects by their first deadline;
//   - the committed position and the stored order passed at the same pair, and the retention gaps the
//     host recorded, past which the read goes on;
//   - at the same pair, the rest of an interval an unavailable answer named, which is not the
//     context's to shorten.
//
// The mailbox is bound to the identity the context holds as at a tail answer, so the order of that
// answer and the hold decides nothing.
func (m *Machine) holdAgain(c *contextState, mb, n *roleMailbox, same bool) {
	switch {
	case !same:
		m.dropRoleWork(c, mb, CountWrongPair, "epoch")
	case mb.expired:
		m.restartRole(c, mb)
	default:
		m.dropRoleFrames(c, mb, CountStaleFrame, "handover")
		m.haltRoleRead(c, mb)
	}
	if same {
		n.committed, n.floor = max(mb.committed, n.committed), max(mb.floor, n.floor)
		n.head = max(mb.head, n.committed)
	}
	n.spans = mb.spans
	n.item, n.hostWaiting, n.run = mb.item, mb.hostWaiting, mb.run
	n.receipt, n.queue, n.lease = mb.receipt, mb.queue, mb.lease
	n.unavailable, n.readHold, n.readWaitMs = mb.unavailable, mb.readHold, mb.readWaitMs
	n.stream = mb.stream
	if c.held != "" {
		m.bindRole(c, n, c.held)
	}
	n.reading, n.owed = true, true
}
