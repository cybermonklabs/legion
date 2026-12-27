package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Handling: a context gives the host one copy or gap at a time, in order, and the next waits until
// the position write of the last is confirmed. A notice of the machine's own goes first, then an
// operator replay's copies; then the held copies of an earlier stream identity; then, while a read
// is in progress, the frames its attempts accepted; otherwise the buffered live frames, by the
// activation rule. A held copy whose place the view passed goes before the next of them, and so does
// a live copy that the read in progress passes without bringing it. Any other frame at or behind
// read_seq is a duplicate, dropped without moving the position; it raises repeats, which a write
// makes durable within a second. A refused copy takes its turn the same way, with its dead letter in
// place of the host.

// pump moves the context, and each role mailbox it holds, as far as their state allows, then sends
// the reads they wait for, the change in progress and the dead letter in progress. A context a scope
// change stops only finishes its item, reports a stream_replaced gap it owes and sends the receipts
// its role mailboxes owe, and while it retires it takes its notices, so a retirement refused retired
// or unknown shows its gap and takes its registration again. At the session's end no context takes
// or sends anything new.
func (m *Machine) pump(c *contextState, now time.Time) {
	if m.ending {
		return
	}
	m.tellSource(c)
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
	} else {
		m.pumpRoles(c, now)
		for c.idle() && (c.replaceQueued || c.retiring != nil && len(c.notices) > 0) {
			m.takeNotice(c, now)
		}
	}
	m.sendDeadLetter(c, now)
}

// next takes one step of the context's work, and says whether it took one. A context parked on a
// newer-format copy still takes its notices: a gap the machine learned, a registration answer.
func (m *Machine) next(c *contextState, now time.Time) bool {
	if c.formatWaiting {
		if c.attempt != nil && c.attempt.closed {
			m.endAttempt(c)
		}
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
	if c.lossCheck != lossChecked {
		return false
	}
	if j := c.first(entryReplay); j >= 0 && c.source.told {
		m.replay(c, j)
		return true
	}
	if c.earlierOwes() {
		return false
	}
	if m.keepPassed(c, i) {
		return true
	}
	if k := m.nextKept(c, i); k >= 0 {
		if !c.source.told {
			return false
		}
		m.takeKept(c, k)
		return true
	}
	if a := c.inherited.attempt; a != nil && a.validated && c.awaitsSource(c.first(entryInherited)) || c.awaitsSource(i) {
		return false
	}
	if m.nextInherited(c, now) {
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
		m.endAttempt(c)
		if a.result != nil {
			m.finishRead(c, a.result)
			if a.missed {
				m.startRead(c)
			}
		}
		return true
	}
	return false
}

func (c *contextState) awaitsSource(i int) bool {
	return i >= 0 && c.holdsForSource(c.buf[i])
}

// holdsForSource says e is a copy, which goes to the host only once it has taken the start's saved
// source place. A gap does not wait for it.
func (c *contextState) holdsForSource(e *entry) bool {
	return !c.source.told && e.copy != nil
}

func (m *Machine) keep(c *contextState, e *entry) {
	k := &c.kept
	at := len(k.buf)
	for i, h := range k.buf {
		if h.frame.MailboxStreamID != e.frame.MailboxStreamID {
			continue
		}
		if h.frame.Subject == e.frame.Subject && h.frame.Sequence == e.frame.Sequence {
			return
		}
		if h.frame.Sequence > e.frame.Sequence {
			at = i
			break
		}
		at = i + 1
	}
	k.buf = slices.Insert(k.buf, at, e)
	k.frames++
	k.bytes += e.size
}

func (m *Machine) accepted(c *contextState, e *entry) bool {
	if e.state == entryWaiting || e.copy == nil || e.replay {
		return false
	}
	f := &e.frame
	switch {
	case m.ofPredecessor(f):
		return c.inherited.attempt != nil && c.inherited.attempt.validated
	case f.MailboxStreamID != c.pos.MailboxStreamID:
		return true
	case f.Subject != c.mailbox:
		return !c.pos.Activated && f.Sequence > c.pos.ReadSeq
	}
	return f.Sequence > max(c.pos.ReadSeq, c.pos.MailboxSeq)
}

func (m *Machine) keepPassed(c *contextState, next int) bool {
	if !c.reading || c.inheritedFirst() {
		return false
	}
	var before uint64
	switch a := c.attempt; {
	case next >= 0 && c.buf[next].framed():
		before = c.buf[next].frame.Sequence
	case next < 0 && a != nil && a.closed && a.result != nil:
		before = a.result.TailSeq + 1
	default:
		return false
	}
	held := len(c.buf)
	for i := 0; i < len(c.buf); {
		if e := c.buf[i]; e.state == entryLive && e.frame.Sequence < before && m.accepted(c, e) {
			m.keep(c, e)
			c.remove(i)
			continue
		}
		i++
	}
	return len(c.buf) < held
}

func (m *Machine) nextKept(c *contextState, next int) int {
	if !c.registered || !c.ready() {
		return -1
	}
	earlier := slices.IndexFunc(c.kept.buf, func(e *entry) bool { return e.frame.MailboxStreamID != c.pos.MailboxStreamID })
	if earlier >= 0 {
		return earlier
	}
	return slices.IndexFunc(c.kept.buf, func(e *entry) bool { return m.placePassed(c, &e.frame, next) })
}

func (m *Machine) placePassed(c *contextState, f *native.Frame, next int) bool {
	in := &c.inherited
	if a := in.attempt; a != nil && a.validated {
		if i := c.first(entryInherited); i >= 0 {
			return slices.Contains(a.pending.Covered, f.MailboxSession) && f.Sequence < c.buf[i].frame.Sequence
		}
		return false
	}
	if m.ofPredecessor(f) {
		return !in.wanted && in.attempt == nil
	}
	switch {
	case c.inheritedFirst():
		return false
	case !c.reading || f.Sequence <= c.pos.ReadSeq:
		return true
	case next >= 0:
		n := c.buf[next]
		return n.framed() && f.Sequence < n.frame.Sequence
	}
	return c.attempt != nil && c.attempt.closed && c.attempt.result != nil
}

func (m *Machine) takeKept(c *contextState, k int) {
	e := c.kept.buf[k]
	c.kept.remove(k)
	if !e.handed || m.admits(c, e) {
		m.handle(c, e)
	}
}

func (c *contextState) brought(f *native.Frame) {
	k := slices.IndexFunc(c.kept.buf, func(e *entry) bool {
		k := &e.frame
		return k.MailboxStreamID == f.MailboxStreamID && k.Subject == f.Subject && k.Sequence == f.Sequence
	})
	if k >= 0 {
		c.kept.remove(k)
	}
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
		m.admit(c, now, n.reg, n.topics)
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
	if g := f.GapBefore; g != nil && !c.gapReported && !c.gapQueued {
		c.gapReported = true
		m.reportGap(c, Gap{Kind: g.Kind, MailboxStreamID: f.MailboxStreamID, FirstSeq: *g.FirstSeq}, nil)
		return
	}
	c.brought(f)
	if f.Subject != c.mailbox && c.pos.Activated {
		c.remove(i)
		m.count(c, CountNotInView, f.Subject)
		return
	}
	c.remove(i)
	m.handle(c, e)
}

// takeLive takes the first buffered live frame. Before the activation point it only starts the
// next merged read. After it, a frame of the context's own mailbox is handled when its
// Nats-Last-Sequence is mailbox_seq; one above it marks a gap, which a catch-up read fills before
// any later frame is handled.
func (m *Machine) takeLive(c *contextState, i int) {
	e := c.buf[i]
	f := &e.frame
	switch {
	case !c.pos.Activated:
		m.startRead(c)
	case f.Subject != c.mailbox:
		c.remove(i)
		m.count(c, CountNotInView, f.Subject)
	case f.LastSequence != c.pos.MailboxSeq:
		m.startRead(c)
	default:
		c.remove(i)
		c.brought(f)
		m.handle(c, e)
	}
}

// handle gives a copy to the host, or takes its permanent refusal, reports a gap marker as a gap,
// receipts a withheld item, and passes any other marker. Such a marker carries nothing for the
// host, so passing it handles nothing: its write has outcome accounted.
func (m *Machine) handle(c *contextState, e *entry) {
	if e.frame.Subject == c.mailbox && e.frame.MailboxStreamID == c.pos.MailboxStreamID && e.frame.Sequence <= c.pos.MailboxSeq && (e.isCopy() || e.frame.Item.Type == native.ItemTypeGap) {
		m.pass(c, &e.frame)
		m.queueWrite(c, native.OutcomeAccounted)
		return
	}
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
		m.hostCall(func(t uint64) Effect { return Deliver{Context: c.id, Ticket: t, Copy: *e.copy} }, func(t uint64) {
			c.item = &item{ticket: t, frame: &e.frame, copy: e.copy, size: e.size}
		})
	case native.ItemTypeGap:
		switch g := e.frame.Item.Gap; g.Kind {
		case native.GapKindWithheld:
			m.withheld(c, &e.frame)
		case native.GapKindContextUnknown:
			key, _ := native.GapLossRecordKey(g.Loss)
			m.reportGap(c, Gap{Kind: GapContextUnknown, Context: g.Context, RecordKey: key}, &e.frame)
		default:
			m.reportGap(c, gapAt(&e.frame, g.Kind), &e.frame)
		}
	default:
		if m.holdPairMarker(c, e) || m.passInherited(c, &e.frame) {
			return
		}
		m.pass(c, &e.frame)
		m.queueWrite(c, native.OutcomeAccounted)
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
	m.hostCall(func(t uint64) Effect { return Deliver{Context: c.id, Ticket: t, Copy: *e.copy} }, func(t uint64) {
		c.item = &item{ticket: t, copy: e.copy}
	})
}

func gapAt(f *native.Frame, kind string) Gap {
	return Gap{Kind: kind, MailboxStreamID: f.MailboxStreamID, MailboxSubject: f.Subject, MailboxSeq: f.Sequence}
}

func (g *Gap) stored() storedCopyKey {
	return storedCopyKey{stream: g.MailboxStreamID, subject: g.MailboxSubject, seq: g.MailboxSeq}
}

func (m *Machine) reportGap(c *contextState, g Gap, f *native.Frame) {
	g.ReloadableIssueState = m.reloadHints(c, &g)
	m.hostCall(func(t uint64) Effect { return ReportGap{Context: c.id, Ticket: t, Gap: g} }, func(t uint64) {
		c.item = &item{ticket: t, frame: f, gap: &g, view: c.view}
	})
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

func (m *Machine) withheld(c *contextState, f *native.Frame) {
	c.withheld.request = f.CatchupRequestID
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

// redeliver gives the host again the copy or gap it answered wait or error for, under a new ticket,
// once no other host call of the context is outstanding (hostBusy) and only when the end's gate
// lets the call go.
func (m *Machine) redeliver(c *contextState) {
	if it := c.item; it != nil && c.hostWaiting && !m.isArmed(c, TimerHost) && !c.hostBusy(nil) {
		if it.copy == nil {
			it.gap.ReloadableIssueState = m.reloadHints(c, it.gap)
		}
		m.hostCall(func(t uint64) Effect {
			if it.copy != nil {
				return Deliver{Context: c.id, Ticket: t, Copy: *it.copy}
			}
			return ReportGap{Context: c.id, Ticket: t, Gap: *it.gap}
		}, func(t uint64) {
			it.ticket, c.hostWaiting = t, false
		})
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

func (m *Machine) pass(c *contextState, f *native.Frame) {
	own := f.Subject == c.mailbox
	if own && c.activatesAt(f) {
		c.pos.Activated = true
	}
	c.pos.ReadSeq = max(c.pos.ReadSeq, f.Sequence)
	if own && c.pos.Activated {
		c.pos.MailboxSeq = max(c.pos.MailboxSeq, f.Sequence)
	}
}

func (m *Machine) passWork(c *contextState, f *native.Frame) {
	m.pass(c, f)
	if !c.pos.Activated && f.Subject == c.mailbox {
		c.pos.MailboxSeq = max(c.pos.MailboxSeq, f.Sequence)
	}
}

func (m *Machine) advance(c *contextState, f *native.Frame) {
	m.passWork(c, f)
	if cp := f.Item.Copy; cp != nil && cp.SourceSeq != nil {
		if cp.SourceStreamID != c.pos.SourceStreamID {
			c.pos.SourceStreamID, c.pos.SourceSeq = cp.SourceStreamID, *cp.SourceSeq
		} else {
			c.pos.SourceSeq = max(c.pos.SourceSeq, *cp.SourceSeq)
		}
	}
}

// activatesAt says frame f, which the position has not passed, is the context's activation point: a
// registration marker of the position's pair, stored above mailbox_seq and, where a restore made
// the position's identity, above its restored_through. While the context reads its view again from
// 0, mailbox_seq stands at the last frame of its own mailbox that it passed before, and a marker at
// or below it is one it passed under an earlier registration, since a resolved pair can come back.
// A marker at or below restored_through is one the restore kept, which cannot show that fan-out has
// rebuilt the view. No rebuild_complete is a point: fan-out's rebuild stores the marker of the
// registration in force before each one.
func (c *contextState) activatesAt(f *native.Frame) bool {
	if f.Sequence <= c.pos.MailboxSeq || c.restored.stream == c.pos.MailboxStreamID && f.Sequence <= c.restored.through {
		return false
	}
	pair, ok := markedPair(f)
	return ok && pair == c.pair()
}

// markedPair is the registration pair that registration marker f names, and false for any other
// frame.
func markedPair(f *native.Frame) (native.ContextRetirementPair, bool) {
	src := f.Item.MarkerSource
	if f.Item.Marker != native.MarkerRegistration || src == nil {
		return native.ContextRetirementPair{}, false
	}
	stream, err := native.RegistrationStream(src.StreamID)
	return native.ContextRetirementPair{Seq: src.Seq, Stream: stream}, err == nil
}

// hostAnswer takes the host's answer for the item with it, the context's or a role mailbox's.
// applied passes a copy as handled; already_applied passes it as a repeat and raises repeats; a
// gap passes with outcome gap; a replay's copy and a held copy of an earlier stream identity pass
// nothing. wait and error move nothing, and the same item goes to the host again after
// Periods.Retry, except in a context a scope change stops, which hands the item on (releaseWaiting).
func (m *Machine) hostAnswer(c *contextState, now time.Time, ticket uint64, outcome HostOutcome) {
	if o := c.overlap; o != nil && o.ticket == ticket {
		c.overlap = nil
		if ch := c.challenge; ch != nil && ch.overlap && ch.report == o {
			ch.report = nil
			ch.overlap = false
			if outcome == HostApplied || outcome == HostAlreadyApplied {
				m.acknowledge(c, now)
			} else {
				ch.askHold = true
				m.arm(c, TimerQuestion, now.Add(m.periods.Retry))
			}
		}
		return
	}
	if mb := c.roleItemOf(ticket); mb != nil {
		m.roleHostAnswer(c, mb, now, outcome)
		m.roleCallReturned(c, mb, now)
		return
	}
	it := c.item
	if it == nil || it.refusal != nil || it.ticket != ticket {
		m.count(c, CountStaleAnswer, "host")
		return
	}
	if outcome == HostUnopened && it.copy != nil {
		m.unopened(c, it)
		return
	}
	if outcome != HostApplied && outcome != HostAlreadyApplied {
		c.hostWaiting = true
		if c.leaving() && repeatable(it) {
			m.releaseWaiting(c)
			return
		}
		m.arm(c, TimerHost, now.Add(m.periods.Retry))
		return
	}
	c.item = nil
	c.hostWaiting = false
	m.disarm(c, TimerHost)
	if g := it.gap; g != nil && g.Kind == native.GapKindRetention && g.MailboxSeq != 0 {
		if m.toldGaps == nil {
			m.toldGaps = map[storedCopyKey]struct{}{}
		}
		m.toldGaps[g.stored()] = struct{}{}
	}
	switch {
	case it.copy != nil && (it.copy.Replay != "" || it.frame.MailboxStreamID != c.pos.MailboxStreamID):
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
	case it.frame != nil:
		m.markerTold(c, now, it)
	case it.gap.Kind == native.GapKindStreamReplaced:
		if m.replace(c, it.gap.MailboxStreamID) {
			m.queueWrite(c, native.OutcomeGap)
		}
	}
}

func (m *Machine) unopened(c *contextState, it *item) {
	c.hostWaiting = false
	m.disarm(c, TimerHost)
	if it.copy.Replay != "" || c.replacing != "" || it.frame.MailboxStreamID != c.pos.MailboxStreamID {
		c.item = nil
		return
	}
	it.ticket, it.copy, it.refusal = 0, nil, &deadLetter{reason: native.UnopenedReason}
}

func (m *Machine) markerTold(c *contextState, now time.Time, it *item) {
	if m.passInherited(c, it.frame) {
		return
	}
	own := it.frame.Subject == c.mailbox
	if it.frame.MailboxStreamID != c.pos.MailboxStreamID || c.replacing != "" || it.view != c.view && !own {
		return
	}
	if it.view != c.view {
		c.pos.MailboxSeq = max(c.pos.MailboxSeq, it.frame.Sequence)
		m.queueWrite(c, native.OutcomeGap)
		return
	}
	m.passWork(c, it.frame)
	if it.gap.Kind == GapContextUnknown && it.gap.Context == c.id && !c.leaving() {
		c.lossCheck = lossAsked
		purpose := tailRecheck
		if c.held == "" {
			purpose = tailConnect
		}
		m.sendTail(c, now, purpose)
	}
	m.queueWrite(c, native.OutcomeGap)
}

// replace restarts the view under identity id once the host holds the stream_replaced gap that
// names it: mailbox_seq and read_seq at 0, from the new stream's first copy, and the watermark, the
// source pair and activated void, since a context keeps its own values only while its
// mailbox_stream_id is current. Where a tail answer named another identity while the host held the
// gap, it moves nothing and says false: that identity's own gap waits in the notices.
func (m *Machine) replace(c *contextState, id string) bool {
	if c.replacing != id {
		return false
	}
	c.view++
	c.replacing = ""
	c.pos.MailboxStreamID = id
	c.pos.MailboxSeq, c.pos.ReadSeq = 0, 0
	c.pos.AccountedSeq, c.pos.AccountedAt = 0, time.Time{}
	c.pos.SourceStreamID, c.pos.SourceSeq = "", 0
	c.pos.Activated = false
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
	m.writes++
	c.writing = &write{id: m.writes, rec: rec}
	c.written = rec
	m.emit(WritePosition{Context: c.id, Write: m.writes, Position: rec})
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
	c.source.learn(nil)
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

// A first-write conflict takes the stored record as a confirmed start. Only a registration
// already in force may replace its pair, with the watermark the position held, bound to the
// position's identity; another mailbox identity goes through a fresh tail.
func (m *Machine) reconcilePosition(c *contextState, in PositionFound) {
	if c.writing == nil || c.writing.id != in.Write {
		m.count(c, CountStaleAnswer, "position")
		return
	}
	inForce := c.pos
	stored := in.Position
	if stored.MailboxSubject != c.mailbox || !native.ValidStreamID(stored.MailboxStreamID) {
		m.positionWriteFailed(c, in.Now, in.Write)
		return
	}
	c.writing = nil
	c.writeHold, c.writeQueued = false, false
	m.disarm(c, TimerWrite)
	c.pos, c.written = stored, stored
	c.source.learn(&stored)
	if c.replacing != "" && c.replacing == stored.MailboxStreamID {
		c.replacing, c.replaceQueued = "", false
		c.notices = slices.DeleteFunc(c.notices, func(n notice) bool { return n.kind == noticeReplaced })
	}
	same := stored.MailboxStreamID == inForce.MailboxStreamID
	if pair := (native.ContextRetirementPair{Seq: inForce.RegistrationSeq, Stream: inForce.RegistrationStream}); c.registered && pair != c.pair() {
		m.takePair(c, pair, inForce.MailboxStreamID, inForce.AccountedSeq, inForce.AccountedAt)
	}
	if !same {
		c.held, c.unmatched = "", true
		m.sendTail(c, in.Now, tailIdentity)
	}
}
