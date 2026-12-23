package nativeclient

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Handling: a context gives the host one copy or gap at a time, in order, and the next waits until
// the position write of the last is confirmed. A notice of the machine's own goes first, then an
// operator replay's copies; then, while a read is in progress, the frames its attempts accepted;
// otherwise the buffered live frames, by the activation rule. A frame at or behind read_seq is a
// duplicate, dropped without moving the position; it raises repeats, which a write makes durable
// within a second. A refused copy takes its turn the same way, with its dead letter in place of the
// host.

// pump moves the context, and each role mailbox it holds, as far as their state allows, then sends
// the reads they wait for, the change in progress and the dead letter in progress. A context a scope
// change stops only finishes its item, and while it retires it takes its notices, so a retirement
// refused retired or unknown shows its gap and takes its registration again. At the session's end
// no context takes or sends anything new.
func (m *Machine) pump(c *contextState, now time.Time) {
	if m.ending {
		return
	}
	if !c.leaving() {
		for {
			m.route(c, now)
			m.validateInherited(c)
			if !m.next(c, now) {
				break
			}
		}
		m.pumpRoles(c, now)
		if !c.formatWaiting {
			m.sendInherited(c, now)
			m.sendRead(c, now)
		}
		m.sendChange(c, now)
	} else if c.retiring != nil {
		for c.idle() && len(c.notices) > 0 {
			m.takeNotice(c, now)
		}
	}
	m.sendDeadLetter(c, now)
}

// next takes one step of the context's work, and says whether it took one. A context parked on a
// newer-format copy still takes its notices: a gap the machine learned, a registration answer.
func (m *Machine) next(c *contextState, now time.Time) bool {
	if c.formatWaiting {
		if c.idle() && len(c.notices) > 0 {
			m.takeNotice(c, now)
			return true
		}
		return false
	}
	state := entryLive
	if c.reading {
		state = entryChained
	}
	i := c.first(state)
	if i >= 0 {
		if e := c.buf[i]; e.gap == nil && e.frame.Sequence <= c.pos.ReadSeq {
			c.remove(i)
			m.duplicate(c, now)
			return true
		}
	}
	if !c.idle() {
		return false
	}
	if len(c.notices) > 0 {
		m.takeNotice(c, now)
		return true
	}
	if j := c.first(entryReplay); j >= 0 {
		m.replay(c, j)
		return true
	}
	if m.nextInherited(c) {
		return true
	}
	if !c.reading {
		if i < 0 {
			return false
		}
		m.takeLive(c, i)
		return true
	}
	if i >= 0 {
		m.takeChained(c, i)
		return true
	}
	if a := c.attempt; a != nil && a.closed {
		c.attempt = nil
		m.tellWithheld(c)
		if a.result != nil {
			m.finishRead(c, a.result)
		}
		return true
	}
	return false
}

func (m *Machine) takeNotice(c *contextState, now time.Time) {
	n := c.notices[0]
	c.notices = c.notices[1:]
	switch n.kind {
	case noticeReplaced:
		c.replaceQueued = false
		if c.replacing != "" {
			m.reportGap(c, Gap{Kind: native.GapKindStreamReplaced, MailboxStreamID: c.replacing}, nil)
		}
	case noticeRegistered:
		m.admit(c, now, n.reg)
	}
}

// takeChained takes the next item of the read: its retention gap, which goes before its first copy
// above the watermark, or the next frame its attempts accepted.
func (m *Machine) takeChained(c *contextState, i int) {
	e := c.buf[i]
	if e.gap != nil {
		c.remove(i)
		c.gapQueued = false
		if !c.gapReported {
			c.gapReported = true
			m.reportGap(c, *e.gap, nil)
		}
		return
	}
	f := &e.frame
	if f.Subject != c.mailbox && c.activated() {
		c.remove(i)
		m.count(c, CountNotInView, f.Subject)
		return
	}
	if g := f.GapBefore; g != nil && !c.gapReported && !c.gapQueued {
		c.gapReported = true
		m.reportGap(c, Gap{Kind: g.Kind, MailboxStreamID: f.MailboxStreamID, FirstSeq: *g.FirstSeq}, nil)
		return
	}
	c.remove(i)
	m.handle(c, e)
}

// takeLive takes the first buffered live frame. Before the activation point it only starts the
// next merged read. After it, a frame of the context's own mailbox is handled when it follows
// mailbox_seq: its Nats-Last-Sequence is mailbox_seq, or, after a refusal marker there, the
// marker's own Nats-Last-Sequence. One above it marks a gap, which a catch-up read fills before any
// later frame is handled.
func (m *Machine) takeLive(c *contextState, i int) {
	e := c.buf[i]
	f := &e.frame
	switch {
	case !c.activated():
		m.startRead(c)
	case f.Subject != c.mailbox:
		c.remove(i)
		m.count(c, CountNotInView, f.Subject)
	case !follows(f.LastSequence, c.pos.MailboxSeq, c.refusal):
		m.startRead(c)
	default:
		c.remove(i)
		m.handle(c, e)
	}
}

// handle gives a copy to the host, or takes its permanent refusal, reports a gap marker as a gap,
// receipts a withheld item, gives the host a refusal marker's notice, and passes any other marker.
// Such a marker carries nothing for the host, so passing it handles nothing: its write has outcome
// accounted.
func (m *Machine) handle(c *contextState, e *entry) {
	switch e.frame.Item.Type {
	case native.ItemTypeCopy:
		if e.newer != nil {
			c.formatWaiting = true
			m.newerFormat(c, e.newer)
			return
		}
		if e.refusal != nil {
			m.refuse(c, e)
			return
		}
		c.tickets++
		c.item = &item{ticket: c.tickets, frame: &e.frame, copy: e.copy}
		m.emit(Deliver{Context: c.id, Ticket: c.tickets, Copy: *e.copy})
	case native.ItemTypeGap:
		switch g := e.frame.Item.Gap; g.Kind {
		case native.GapKindWithheld:
			m.withheld(c, &e.frame)
		case native.GapKindContextUnknown:
			// DecodeFrame takes as Envoy-Gap-Loss only a loss identity GapLossRecordKey takes.
			key, _ := native.GapLossRecordKey(g.Loss)
			m.reportGap(c, Gap{Kind: GapContextUnknown, Context: g.Context, RecordKey: key}, &e.frame)
		default:
			m.reportGap(c, Gap{
				Kind:            g.Kind,
				MailboxStreamID: e.frame.MailboxStreamID,
				MailboxSubject:  e.frame.Subject,
				MailboxSeq:      e.frame.Sequence,
			}, &e.frame)
		}
	default:
		if e.frame.Item.Marker == native.MarkerRefusal {
			m.reportRefusal(c, &e.frame)
			return
		}
		if m.holdPairMarker(c, e) || m.passInherited(c, &e.frame) {
			return
		}
		m.pass(c, &e.frame)
		m.queueWrite(c, native.OutcomeAccounted)
	}
}

// reportRefusal gives the host the notice of refusal marker f as a gap report is given, and moves
// no position until the host answers applied or already-applied (hostAnswer): fan-out deletes the
// marker once the handled position passes it, so a notice lost after that write is lost for good.
func (m *Machine) reportRefusal(c *contextState, f *native.Frame) {
	c.tickets++
	c.item = &item{ticket: c.tickets, frame: f}
	m.emit(ReportRefusal{Context: c.id, Ticket: c.tickets, Notice: refusalNotice(c.id, f)})
}

// refusalNotice is context ctx's notice of refusal marker f. Its id is taken over what a
// republished and a catch-up frame both carry, never from Nats-Msg-Id, which a catch-up frame does
// not carry.
func refusalNotice(ctx string, f *native.Frame) RefusalNotice {
	r := f.Item.Refusal
	// DecodeFrame takes a refusal marker only on a session mailbox, with a count, times and limit
	// FanoutMarkerID takes.
	id, _ := native.FanoutMarkerID(native.FanoutMarker{
		Kind:           native.MarkerRefusal,
		MailboxSubject: f.Subject,
		RefusalCount:   r.Count,
		RefusalFirstMs: r.FirstMs,
		RefusalLastMs:  r.LastMs,
		RefusalLimit:   r.Limit,
	})
	return RefusalNotice{
		Context:        ctx,
		MailboxSubject: f.Subject,
		MarkerID:       id,
		Count:          r.Count,
		First:          time.UnixMilli(r.FirstMs).UTC(),
		Latest:         time.UnixMilli(r.LastMs).UTC(),
		Limit:          r.Limit,
	}
}

// replay gives the host the replay's copy at buffer index i, which passes no frame: whatever the
// host answers, no position moves.
func (m *Machine) replay(c *contextState, i int) {
	e := c.buf[i]
	c.remove(i)
	if e.newer != nil {
		m.newerFormat(c, e.newer)
		return
	}
	c.tickets++
	c.item = &item{ticket: c.tickets, copy: e.copy}
	m.emit(Deliver{Context: c.id, Ticket: c.tickets, Copy: *e.copy})
}

func (m *Machine) reportGap(c *contextState, g Gap, f *native.Frame) {
	g.ReloadableIssueState = m.reloadHints(c, &g)
	c.tickets++
	c.item = &item{ticket: c.tickets, frame: f, gap: &g}
	m.emit(ReportGap{Context: c.id, Ticket: c.tickets, Gap: g})
}

// reloadHints are the reload hints of gap g, which context c reports: for a gap that names its
// context, a challenge's or a context_unknown marker's, those of that context's applied follows,
// and none where the machine serves no such context, so every copy of one loss gives the host one
// list; for any other, c's own.
func (m *Machine) reloadHints(c *contextState, g *Gap) []IssueState {
	if g.Context == "" {
		return c.reloadableIssueState()
	}
	if named := m.contexts[g.Context]; named != nil {
		return named.reloadableIssueState()
	}
	return nil
}

// withheldCount is the count of withheld items a context passed for one catch-up request, its
// request id.
type withheldCount struct {
	request string
	count   uint64
}

// withheld passes a withheld item, the place of a copy of the context's own mailbox that its token
// no longer sees: its receipt has outcome gap, so mailbox_seq passes it, and the host is shown
// nothing of it but the count of its request's withheld items, once that request's read ends.
func (m *Machine) withheld(c *contextState, f *native.Frame) {
	if c.withheld.request != f.CatchupRequestID {
		m.tellWithheld(c)
		c.withheld.request = f.CatchupRequestID
	}
	c.withheld.count++
	if m.passInherited(c, f) {
		return
	}
	m.pass(c, f)
	m.queueWrite(c, native.OutcomeGap)
}

// tellWithheld tells the host how many withheld items the context passed for the last request that
// held one, once.
func (m *Machine) tellWithheld(c *contextState) {
	if c.withheld.count > 0 {
		m.emit(WithheldCopies{Context: c.id, Count: c.withheld.count})
	}
	c.withheld = withheldCount{}
}

// redeliver gives the host again the copy, gap or refusal marker's notice it answered wait or error
// for, under a new ticket.
func (m *Machine) redeliver(c *contextState) {
	it := c.item
	if it == nil || !c.hostWaiting {
		return
	}
	c.hostWaiting = false
	c.tickets++
	it.ticket = c.tickets
	switch {
	case it.copy != nil:
		m.emit(Deliver{Context: c.id, Ticket: it.ticket, Copy: *it.copy})
	case it.gap == nil:
		m.emit(ReportRefusal{Context: c.id, Ticket: it.ticket, Notice: refusalNotice(c.id, it.frame)})
	default:
		it.gap.ReloadableIssueState = m.reloadHints(c, it.gap)
		m.emit(ReportGap{Context: c.id, Ticket: it.ticket, Gap: *it.gap})
	}
}

func (c *contextState) reloadableIssueState() []IssueState {
	hints := contracts.IssueReloadHints(c.topics)
	var state []IssueState
	if len(hints) > 0 {
		state = make([]IssueState, len(hints))
		for i, hint := range hints {
			state[i] = IssueState{Kind: string(hint.Kind), Project: hint.Project, Key: hint.Key}
		}
	}
	return state
}

// pass moves the position past frame f: read_seq always, and mailbox_seq for the context's own
// mailbox, where it keeps whether f is a refusal marker (follows). A marker that is the context's
// activation point sets it.
func (m *Machine) pass(c *contextState, f *native.Frame) {
	own := f.Subject == c.mailbox
	c.pos.ReadSeq = max(c.pos.ReadSeq, f.Sequence)
	if own {
		c.pos.MailboxSeq = max(c.pos.MailboxSeq, f.Sequence)
		c.refusal = refusalLinkOf(f)
	}
	if own && !c.act.known && c.activatesAt(f) {
		c.act = activation{known: true, point: f.Sequence}
	}
}

// advance passes frame f, and for a copy the host handled moves source_seq under its source
// stream: source_seq is the highest source the context handled, which a refused copy is not.
func (m *Machine) advance(c *contextState, f *native.Frame) {
	m.pass(c, f)
	if cp := f.Item.Copy; cp != nil && cp.SourceSeq != nil {
		if cp.SourceStreamID != c.pos.SourceStreamID {
			c.pos.SourceStreamID, c.pos.SourceSeq = cp.SourceStreamID, *cp.SourceSeq
		} else {
			c.pos.SourceSeq = max(c.pos.SourceSeq, *cp.SourceSeq)
		}
	}
}

// A kept marker cannot prove that fan-out has rebuilt the view. An absent boundary instead
// certifies that no recorded restore kept a copy of this stream.
func (c *contextState) activatesAt(f *native.Frame) bool {
	if f.Item.Type != native.ItemTypeMarker {
		return false
	}
	if c.act.replaced && c.act.through != nil {
		if f.Sequence <= *c.act.through {
			return false
		}
		if f.Item.Marker == native.MarkerRebuildComplete {
			return true
		}
	}
	src := f.Item.MarkerSource
	if f.Item.Marker != native.MarkerRegistration || src == nil || src.Seq != c.pos.RegistrationSeq || f.Sequence <= c.act.floor {
		return false
	}
	stream, err := native.RegistrationStream(src.StreamID)
	return err == nil && stream == c.pos.RegistrationStream
}

// hostAnswer takes the host's answer for the item with it, the context's or a role mailbox's.
// applied passes a copy as handled; already_applied passes it as a repeat and raises repeats; a
// gap passes with outcome gap; a refusal marker's notice passes the marker with outcome accounted,
// as a marker passes, for it takes no receipt of its own; a replay's copy passes nothing. wait and
// error move nothing, and the same item goes to the host again after Periods.Retry.
func (m *Machine) hostAnswer(c *contextState, now time.Time, ticket uint64, outcome HostOutcome) {
	if mb := c.roleItemOf(ticket); mb != nil {
		m.roleHostAnswer(c, mb, now, outcome)
		return
	}
	it := c.item
	if it == nil || it.refusal != nil || it.ticket != ticket {
		m.count(c, CountStaleAnswer, "host")
		return
	}
	if outcome != HostApplied && outcome != HostAlreadyApplied {
		c.hostWaiting = true
		m.arm(c, TimerHost, now.Add(m.periods.Retry))
		return
	}
	c.item = nil
	c.hostWaiting = false
	m.disarm(c, TimerHost)
	switch {
	case it.copy != nil && it.copy.Replay != "":
		// A replay's copy moves no position and writes nothing.
	case it.copy != nil:
		if m.passInherited(c, it.frame) {
			return
		}
		m.advance(c, it.frame)
		if outcome == HostAlreadyApplied {
			c.pos.Repeats++
			m.queueWrite(c, native.OutcomeRepeat)
			return
		}
		m.queueWrite(c, native.OutcomeHandled)
	case it.gap == nil && it.frame != nil:
		if m.passInherited(c, it.frame) {
			return
		}
		m.pass(c, it.frame)
		m.queueWrite(c, native.OutcomeAccounted)
	case it.frame != nil:
		if m.passInherited(c, it.frame) {
			return
		}
		m.advance(c, it.frame)
		m.queueWrite(c, native.OutcomeGap)
	case it.gap.Kind == native.GapKindStreamReplaced:
		if m.replace(c) {
			m.queueWrite(c, native.OutcomeGap)
		}
	}
}

// replace restarts the view under the new identity once the host holds the stream_replaced gap:
// mailbox_seq and read_seq at 0, from the new stream's first copy, the watermark and the source
// pair void, since a context keeps its own values only while its mailbox_stream_id is current, and
// the activation point the stream_replaced path's rule finds through the restored_through the tail
// answer named (activation).
func (m *Machine) replace(c *contextState) bool {
	id := c.replacing
	if id == "" {
		return false
	}
	c.replacing = ""
	c.pos.MailboxStreamID = id
	c.pos.MailboxSeq, c.pos.ReadSeq = 0, 0
	c.pos.AccountedSeq, c.pos.AccountedAt = 0, time.Time{}
	c.pos.SourceStreamID, c.pos.SourceSeq = "", 0
	c.act = activation{replaced: true, through: c.restoredThrough}
	c.restoredThrough = nil
	m.startRead(c)
	return true
}

// queueWrite writes the position with outcome, once no other write is in flight. A queued write
// carries every move made while it waits: an accounted move joins it and keeps its outcome, so the
// record that carries a handled copy, a repeat, a refusal, a gap or a registration names that and
// never accounted; any other outcome is the latest move's, and replaces the queued one.
func (m *Machine) queueWrite(c *contextState, outcome native.PositionOutcome) {
	if !c.writeQueued || outcome != native.OutcomeAccounted {
		c.pos.Outcome = outcome
	}
	c.writeQueued = true
	m.flushWrite(c)
}

// flushWrite sends the write the context owes when none is in flight: an item's or an accounted
// move's, or else a write of the record last written with the repeats it lacks. That second write
// moves no sequence and keeps the outcome, so a duplicate behind the position changes neither.
func (m *Machine) flushWrite(c *contextState) {
	if c.writing != nil {
		return
	}
	var rec native.NativePosition
	switch {
	case c.writeQueued:
		c.writeQueued = false
		rec = c.pos
	case c.hasRecord() && c.written.Repeats != c.pos.Repeats:
		rec = c.written
		rec.Repeats = c.pos.Repeats
	default:
		return
	}
	c.writes++
	c.writing = &write{id: c.writes, rec: rec}
	c.written = rec
	m.emit(WritePosition{Context: c.id, Write: c.writes, Position: rec})
	m.disarm(c, TimerRepeats)
}

// positionWritten takes a write's confirmation, also one that comes after a report of its failure:
// the record is durable either way.
func (m *Machine) positionWritten(c *contextState, id uint64) {
	if c.writing == nil || c.writing.id != id {
		m.count(c, CountStaleAnswer, "position")
		return
	}
	c.writing = nil
	c.writeHold = false
	m.disarm(c, TimerWrite)
	m.flushWrite(c)
}

func (m *Machine) positionWriteFailed(c *contextState, now time.Time, id uint64) {
	if c.writing == nil || c.writing.id != id || c.writeHold {
		m.count(c, CountStaleAnswer, "position")
		return
	}
	c.writeHold = true
	m.arm(c, TimerWrite, now.Add(m.periods.Retry))
}

// duplicate counts a frame at or behind the position and raises repeats, which the write in
// flight's confirmation, or a write one second from now, makes durable.
func (m *Machine) duplicate(c *contextState, now time.Time) {
	m.count(c, CountDuplicate, "")
	c.pos.Repeats++
	if c.writing == nil && !m.isArmed(c, TimerRepeats) {
		m.arm(c, TimerRepeats, now.Add(repeatsFlush))
	}
}
