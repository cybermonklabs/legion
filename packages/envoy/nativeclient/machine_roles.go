package nativeclient

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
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
//     stored order and goes to the dead-letter intake instead (machine_refusals.go): the mailbox
//     passes it, and queues its receipt, only once the dead letter is durable.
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

	// committed is the project's committed role position. head is the last sequence the mailbox's
	// stored order passed, at or above committed, and spans the retention descriptors the host
	// recorded under stream, through which the traversal goes on (reach).
	committed uint64
	head      uint64
	spans     []span
	// stream is the mailbox_stream_id the traversal is bound to, "" until the context holds one;
	// replacing is a new identity whose stream_replaced gap is owed.
	stream    string
	replacing string
	// run numbers the traversal: a new epoch or an ended pair starts another, and the host's
	// answer for an item taken in an earlier run moves nothing.
	run uint64

	// buf is every frame taken and not yet handled or dropped, in arrival order, with a read
	// answer's gap placed among the read's frames; frames and bytes measure it against the
	// buffer's bounds.
	buf    []*roleEntry
	frames int
	bytes  int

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
	queue   []uint64
	lease   uint64
}

// span is a recorded retention descriptor's interval (from, through].
type span struct {
	from, through uint64
}

// roleEntry is one buffered role frame, or a gap a read's answer named (frame zero). A copy frame
// holds its copy, or the permanent refusal it takes its place with.
type roleEntry struct {
	frame   native.Frame
	copy    *Copy
	refusal *deadLetter
	gap     *Gap
	size    int
	// arrived numbers the frame among every frame the context took.
	arrived     uint64
	state       entryState
	tailStarted bool
}

// framed says the entry is a frame: DecodeFrame takes no frame at sequence 0.
func (e *roleEntry) framed() bool {
	return e.frame.Sequence != 0
}

// isCopy says the entry is a data copy's frame: one the host can be given, or a refused one.
func (e *roleEntry) isCopy() bool {
	return e.copy != nil || e.refusal != nil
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

// roleItem is the mailbox's copy or gap with the host, or the permanent refusal whose dead letter
// is in progress.
type roleItem struct {
	ticket  uint64
	run     uint64
	entry   *roleEntry
	refusal *deadLetter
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

// receipt is the pending receipt of one role mailbox: its message's sequence and its last
// attempt.
type receipt struct {
	seq     uint64
	attempt uint64
	state   receiptState
}

// newRoleState is the state of held role h, or an error naming what h gets wrong.
func newRoleState(h HeldRole) (*roleState, error) {
	if len(h.Projects) == 0 {
		return nil, fmt.Errorf("role %q names no project", h.Role)
	}
	r := &roleState{name: h.Role, generation: h.HolderGeneration, epoch: h.HolderEpoch}
	for _, p := range h.Projects {
		subject, err := native.RoleMailboxSubject(p.Project, h.Role)
		if err != nil {
			return nil, err
		}
		if r.mailbox(subject) != nil {
			return nil, fmt.Errorf("role %q names project %q twice", h.Role, p.Project)
		}
		r.mailboxes = append(r.mailboxes, &roleMailbox{role: r, project: p.Project, subject: subject, committed: p.Position, head: p.Position})
	}
	slices.SortFunc(r.mailboxes, func(a, b *roleMailbox) int { return cmp.Compare(a.project, b.project) })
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
			if it := mb.item; it != nil && it.refusal == nil && it.ticket == ticket {
				return mb
			}
		}
	}
	return nil
}

// roleRefusalOf is the role mailbox whose dead letter has its attempt id in flight.
func (c *contextState) roleRefusalOf(id string) *roleMailbox {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			if it := mb.item; it != nil && it.refusal != nil && it.refusal.id != "" && it.refusal.id == id {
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

func (mb *roleMailbox) receiptRequest(seq uint64) native.RoleReceiptRequest {
	return native.RoleReceiptRequest{
		Role:             mb.role.name,
		Project:          mb.project,
		ReceiptSeq:       seq,
		HolderGeneration: mb.role.generation,
		HolderEpoch:      mb.role.epoch,
	}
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
		Queued:           slices.Clone(mb.queue),
	}
	if mb.receipt != nil {
		v.Pending = mb.receipt.seq
	}
	return v, true
}

// takeRole takes a frame of a role mailbox, whose header weighs size with its body data: only of
// a role mailbox the context holds, and a live role frame only at the held pair. A copy frame holds
// its copy or its permanent refusal.
func (m *Machine) takeRole(c *contextState, now time.Time, f native.Frame, data []byte, size int) {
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
	e := &roleEntry{frame: f, size: size}
	switch {
	case f.Item.Copy != nil:
		e.copy, e.refusal = m.decodeCopy(&f, data)
	case f.Item.Gap != nil:
		e.gap = &Gap{Kind: f.Item.Gap.Kind, MailboxStreamID: f.MailboxStreamID, MailboxSubject: f.Subject, MailboxSeq: f.Sequence, RoleGap: f.Item.Gap}
	}
	if mb.frames+1 > m.bufferFrames || mb.bytes+size > m.bufferBytes {
		m.roleOverflow(c, mb)
		return
	}
	c.arrivals++
	e.arrived = c.arrivals
	mb.buf = append(mb.buf, e)
	mb.frames++
	mb.bytes += size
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

// removeRole takes entry i out of the mailbox's buffer.
func (m *Machine) removeRole(mb *roleMailbox, i int) {
	if e := mb.buf[i]; e.framed() {
		mb.frames--
		mb.bytes -= e.size
	}
	mb.buf = slices.Delete(mb.buf, i, i+1)
}

// first is the index of the mailbox's first buffered entry in state s, or -1.
func (mb *roleMailbox) first(s entryState) int {
	for i, e := range mb.buf {
		if e.state == s {
			return i
		}
	}
	return -1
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
					m.removeRole(mb, i)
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
				// The read in progress counts in the replaced stream's sequences, so it ends here, and
				// so does a dead letter's refused copy, which the restarted traversal meets again.
				m.endRoleRead(c, mb)
				if it := mb.item; it != nil && it.refusal != nil {
					mb.item = nil
					m.disarmTimer(mb.timer(c, TimerDeadLetter))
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
		m.removeRole(mb, i)
	}
}

// chainRole applies the catch-up chain rule to a role read's frame e, and counts it when it fails.
func (m *Machine) chainRole(c *contextState, mb *roleMailbox, e *roleEntry) bool {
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

// pumpRoles moves each role mailbox as far as its state allows, then sends the read, the receipt
// and the dead letter it waits for.
func (m *Machine) pumpRoles(c *contextState, now time.Time) {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			for {
				m.routeRole(c, mb, now)
				if !m.nextRole(c, mb, now) {
					break
				}
			}
			m.sendRoleRead(c, mb, now)
			m.sendNextReceipt(c, mb, now)
			m.sendRoleDeadLetter(c, mb, now)
		}
	}
}

// nextRole takes one step of the mailbox's work, and says whether it took one: the stream_replaced
// gap it owes, then while a read is in progress the read's items, otherwise its live frames.
func (m *Machine) nextRole(c *contextState, mb *roleMailbox, now time.Time) bool {
	if mb.role.ended || mb.item != nil {
		return false
	}
	if mb.replacing != "" {
		m.giveRole(c, mb, &roleEntry{gap: &Gap{Kind: native.GapKindStreamReplaced, MailboxStreamID: mb.replacing, MailboxSubject: mb.subject}})
		return true
	}
	state := entryLive
	if mb.reading {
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
		m.removeRole(mb, i)
		m.count(c, CountDuplicate, "")
		return true
	}
	if waits(e, reach) {
		return m.roleWait(c, mb, now)
	}
	m.removeRole(mb, i)
	m.giveRole(c, mb, e)
	return true
}

// waits says entry e waits for the item its predecessor names, the mailbox's stored order being
// passed to reach. A read answer's gap is placed in stored order and a retention descriptor goes
// before the copies above its from, so neither waits; a scalar gap whose covered message is passed
// is reported however its position was passed.
func waits(e *roleEntry, reach uint64) bool {
	switch {
	case !e.framed():
		return false
	case e.gap == nil:
		return *e.frame.RolePredecessor > reach
	case e.gap.RoleGap.Form == native.GapFormRange:
		return false
	default:
		return *e.frame.RolePredecessor > reach && *e.gap.RoleGap.CoveredSeq > reach
	}
}

// roleWait holds the mailbox's next item, whose predecessor is not passed: it reads the gap
// through an ordered read first, and gives the host nothing until that read is done. A read that
// ended without the item reads again: at once when its attempt was lost, after Periods.Retry when
// it was complete.
func (m *Machine) roleWait(c *contextState, mb *roleMailbox, now time.Time) bool {
	if !mb.reading {
		mb.reading = true
		return true
	}
	a := mb.read
	if a == nil || !a.closed {
		return false
	}
	m.dropRoleChain(mb)
	mb.read = nil
	if a.done {
		m.holdRoleRead(c, mb, now)
	}
	return true
}

// endOfRoleRead takes the end of a read whose items are all taken: a complete one ends the read,
// unless the live frame next in line still waits for its predecessor; an attempt that ended
// without its answer starts the next from where the stored order is passed.
func (m *Machine) endOfRoleRead(c *contextState, mb *roleMailbox, now time.Time) bool {
	a := mb.read
	if a == nil || !a.closed {
		return false
	}
	mb.read = nil
	if !a.done {
		return true
	}
	if i := mb.first(entryLive); i >= 0 {
		if e := mb.buf[i]; !(e.isCopy() && e.frame.Sequence <= mb.reach()) && waits(e, mb.reach()) {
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
			m.removeRole(mb, i)
			continue
		}
		i++
	}
}

// giveRole gives entry e to the host: a copy to handle, a gap to record. A refused copy goes to
// the dead-letter intake instead, which pumpRoles sends.
func (m *Machine) giveRole(c *contextState, mb *roleMailbox, e *roleEntry) {
	if e.refusal != nil {
		m.count(c, e.refusal.reason, e.refusal.detail)
		mb.item = &roleItem{run: mb.run, entry: e, refusal: e.refusal}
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

// sendRoleDeadLetter sends the next attempt of the mailbox's dead letter, once the context is
// connected and holds the identity the refused frame names and the mailbox is bound to.
func (m *Machine) sendRoleDeadLetter(c *contextState, mb *roleMailbox, now time.Time) {
	it := mb.item
	if it == nil || it.refusal == nil || !c.subscribed || c.held != it.entry.frame.MailboxStreamID || mb.stream != c.held || mb.replacing != "" {
		return
	}
	m.sendRefusal(c, it.refusal, it.entry.frame.Sequence, mb.timer(c, TimerDeadLetter), now)
}

// roleDeadLetterAnswer takes the answer of the mailbox's dead letter. Once the dead letter is
// durable the mailbox passes the refused copy and queues its receipt, so the committed role
// position moves past it as past a handled copy.
func (m *Machine) roleDeadLetterAnswer(c *contextState, mb *roleMailbox, now time.Time, ans listenerwire.CatchupDeadLetterAnswer) {
	it := mb.item
	if !m.deadLettered(c, it.refusal, mb.timer(c, TimerDeadLetter), now, ans) {
		return
	}
	mb.item = nil
	seq := it.entry.frame.Sequence
	mb.head = max(mb.reach(), seq)
	mb.queue = append(mb.queue, seq)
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
		mb.queue = append(mb.queue, e.frame.Sequence)
	case e.gap.Kind == native.GapKindStreamReplaced:
		m.replaceRole(mb)
	case e.gap.RoleGap.Form == native.GapFormRange:
		mb.spans = append(mb.spans, span{from: *e.gap.RoleGap.From, through: *e.gap.RoleGap.Through})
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
	cursor := mb.reach()
	req := listenerwire.CatchupCatchupRequest{RequestID: m.newRequestID(), MailboxSeq: &cursor}
	mb.read = &roleRead{id: req.RequestID, head: cursor}
	m.emit(SendRoleCatchup{Context: c.id, Project: mb.project, Role: mb.role.name, Request: req})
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

// roleReadAnswer takes the answer of the mailbox's pending read. A complete answer's gap, gap
// evidence at or below the cursor too, goes among the read's items before the first at or above
// the sequence it covers.
func (m *Machine) roleReadAnswer(c *contextState, mb *roleMailbox, now time.Time, ans listenerwire.CatchupCatchupAnswer) {
	a := mb.read
	m.closeRoleRead(c, mb)
	ref, r := ans.Refusal, ans.Result
	switch {
	case ref != nil && retryable(ref.Code):
		mb.readHold = true
		m.armTimer(mb.timer(c, TimerRoleRead), now.Add(m.retryAfter(ref)))
		return
	case ref != nil || r == nil:
		m.count(c, CountRefusal, refusalCode(ref))
		mb.readHold = true
		m.armTimer(mb.timer(c, TimerRoleRead), now.Add(m.periods.Heartbeat))
		return
	}
	if r.MailboxStreamID != mb.stream || (r.Gap != nil && r.Gap.Kind == native.GapKindStreamReplaced) {
		// The stream's identity changed during the read: a tail answer decides it first.
		if c.tail == nil {
			m.sendTail(c, now, tailIdentity)
		}
		return
	}
	if r.BoundEnded || r.LastFrameSeq != a.head {
		return
	}
	g := r.Gap
	if g == nil {
		a.done = true
		return
	}
	covered := g.FirstSeq
	digest, err := native.GapDigest(mb.subject, r.MailboxStreamID, covered)
	if err != nil {
		m.count(c, CountRefusal, err.Error())
		return
	}
	a.done = true
	e := &roleEntry{state: entryChained, gap: &Gap{
		Kind:            g.Kind,
		MailboxStreamID: r.MailboxStreamID,
		MailboxSubject:  mb.subject,
		RoleGap:         &native.FrameGap{Kind: g.Kind, Form: native.GapFormScalar, CoveredSeq: &covered, Digest: digest},
	}}
	at := len(mb.buf)
	for i, b := range mb.buf {
		if b.state == entryChained && b.frame.Sequence >= covered {
			at = i
			break
		}
	}
	mb.buf = slices.Insert(mb.buf, at, e)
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
	mb.receipt = &receipt{seq: mb.queue[0]}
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
	m.emit(SendReceipt{Context: c.id, Attempt: r.attempt, Request: mb.receiptRequest(r.seq)})
	m.armTimer(mb.timer(c, TimerReceipt), now.Add(m.periods.RoleAnswer))
}

// receiptAnswer takes the answer to a receipt's attempt: only of the pending receipt, at its
// sequence and at the pair it was sent at, and the first answer of that attempt. success completes
// it, also with a position above its sequence, and the next goes; retry sends the same receipt
// again after its interval; a refusal ends the pair.
func (m *Machine) receiptAnswer(c *contextState, now time.Time, in ReceiptAnswer) {
	var mb *roleMailbox
	if subject, err := in.Request.MailboxSubject(); err == nil {
		mb = c.roleMailbox(subject)
	}
	if mb == nil || mb.receipt == nil || mb.receipt.state == receiptRetry || in.Attempt != mb.receipt.attempt ||
		in.Request != mb.receiptRequest(mb.receipt.seq) || in.Answer.ReceiptSeq != mb.receipt.seq {
		m.count(c, CountStaleAnswer, "receipt")
		return
	}
	m.disarmTimer(mb.timer(c, TimerReceipt))
	switch in.Answer.Outcome {
	case native.ReceiptOutcomeSuccess:
		mb.receipt = nil
		mb.committed = max(mb.committed, in.Answer.Position)
		mb.head = max(mb.head, mb.committed)
	case native.ReceiptOutcomeRetry:
		mb.receipt.state = receiptRetry
		m.armTimer(mb.timer(c, TimerReceipt), now.Add(max(m.periods.Retry, time.Duration(in.Answer.RetryAfterMs)*time.Millisecond)))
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
	m.emit(ReadLease{Context: c.id, Attempt: mb.lease, Role: mb.role.name})
	m.armTimer(mb.timer(c, TimerLease), now.Add(m.periods.RoleAnswer))
}

// leaseAnswer takes a lease read's answer: while it names this session as holder at the held
// pair, the receipt of unknown result goes again; any other lease ends the pair.
func (m *Machine) leaseAnswer(c *contextState, now time.Time, in LeaseAnswer) {
	var mb *roleMailbox
	for _, r := range c.roles {
		for _, b := range r.mailboxes {
			if b.lease != 0 && b.lease == in.Attempt {
				mb = b
			}
		}
	}
	if mb == nil || in.Read.Role != mb.role.name {
		m.count(c, CountStaleAnswer, "lease")
		return
	}
	mb.lease = 0
	m.disarmTimer(mb.timer(c, TimerLease))
	rd := in.Read
	if rd.Lease == native.LeaseHeld && rd.Holder == m.session && rd.HolderGeneration == mb.role.generation && rd.HolderEpoch == mb.role.epoch {
		if r := mb.receipt; r != nil && r.state == receiptUnknown {
			m.sendReceipt(c, mb, now)
		}
		return
	}
	m.endRole(c, mb.role, fmt.Sprintf("lease %s %s.%d.%d", rd.Lease, rd.Holder, rd.HolderGeneration, rd.HolderEpoch))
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
// its receipts and lease read, the host's answer for the item with it, and a dead letter's refused
// copy, which the next traversal meets again.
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
	if it := mb.item; it != nil && it.refusal != nil {
		mb.item = nil
		m.disarmTimer(mb.timer(c, TimerDeadLetter))
	}
}

// roleHeld takes a claim answer's lease. At the pair the context holds, the committed positions
// only rise. At another pair, or after the held pair ended, it is a new epoch: it inherits no
// receipt and reads each mailbox again from the committed position its lease names.
func (m *Machine) roleHeld(c *contextState, now time.Time, h HeldRole) {
	next, err := newRoleState(h)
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
	if !r.ended && r.generation == h.HolderGeneration && r.epoch == h.HolderEpoch {
		for _, n := range next.mailboxes {
			mb := r.mailbox(n.subject)
			if mb == nil {
				n.role, n.stream, n.reading = r, c.held, true
				r.mailboxes = append(r.mailboxes, n)
				continue
			}
			mb.committed = max(mb.committed, n.committed)
			mb.head = max(mb.head, mb.committed)
		}
		slices.SortFunc(r.mailboxes, func(a, b *roleMailbox) int { return cmp.Compare(a.project, b.project) })
		return
	}
	r.generation, r.epoch, r.ended = h.HolderGeneration, h.HolderEpoch, false
	old := r.mailboxes
	r.mailboxes = nil
	for _, n := range next.mailboxes {
		mb := mailboxIn(old, n.subject)
		if mb == nil {
			mb = n
			mb.stream = c.held
		} else {
			m.dropRoleWork(c, mb, "epoch")
			mb.committed, mb.head = n.committed, n.committed
		}
		mb.role = r
		mb.reading = true
		r.mailboxes = append(r.mailboxes, mb)
	}
	for _, mb := range old {
		if r.mailbox(mb.subject) == nil {
			m.dropRoleWork(c, mb, "epoch")
		}
	}
}

// rolesDisconnected drops what went with the connection: each mailbox's buffered frames and read,
// and the pending receipt's answer, whose result is now unknown, the lease read in flight, and a
// dead letter's attempt in flight, which goes again on the next connection. The item with the host
// goes on.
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
			if it := mb.item; it != nil && it.refusal != nil && it.refusal.id != "" {
				it.refusal.id = ""
				m.disarmTimer(mb.timer(c, TimerDeadLetter))
			}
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
			// No answer within R: the attempt is lost, and the next one starts from the cursor once
			// the items it accepted are taken.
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
	case TimerDeadLetter:
		if it := mb.item; it != nil && it.refusal != nil {
			// No answer within R, or the retry of a refused or failed attempt: pumpRoles sends the
			// next one under a new request id.
			it.refusal.wake()
		}
	}
}
