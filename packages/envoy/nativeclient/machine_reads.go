package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The catch-up service's requests: the tail check, the catch-up read and the registration. A
// context has at most one of each in progress. Each attempt has a request id of its own, so a new
// attempt after a refusal or a lost answer is never taken for an earlier one; a registration is a
// change, whose change id every attempt keeps, so the service answers a retry as it answered the
// registration and stores the registration once. The machine takes one answer per request: the
// first that names the pending attempt's request id. It counts any other, and a request with no
// answer within Periods.CatchupAnswer (R) is lost.

// sendTail sends a tail request for purpose. At the session's end the connection carries the
// retirements alone.
func (m *Machine) sendTail(c *contextState, now time.Time, purpose tailPurpose) {
	if !c.subscribed || m.ending {
		c.tail = nil
		return
	}
	c.tail = &tailRequest{id: m.newRequestID(), sentAt: c.arrivals, purpose: purpose, pending: true, recheck: c.recheckOwed, admissions: c.admissions, progress: slices.Clone(c.inherited.progress)}
	m.emit(SendTail{Context: c.id, Request: listenerwire.CatchupTailRequest{RequestID: c.tail.id, Progress: tailProgress(c.tail.progress)}})
	m.arm(c, TimerTail, now.Add(m.periods.CatchupAnswer))
}

// heartbeat is the period's tail check, of a context that reads nothing now. A read of its own
// that waits unsent behind predecessor mail reads nothing yet, so the check still goes.
func (m *Machine) heartbeat(c *contextState, now time.Time) {
	m.arm(c, TimerHeartbeat, now.Add(m.periods.Heartbeat))
	if c.subscribed && c.registered && c.held != "" && c.tail == nil && (!c.reading || (c.attempt == nil && c.inherited.wanted)) {
		m.sendTail(c, now, tailHeartbeat)
	}
}

// tailAnswer takes a tail request's answer, whose restored_through, for a new mailbox identity,
// is restored (nil for none).
func (m *Machine) tailAnswer(c *contextState, now time.Time, ans listenerwire.CatchupTailAnswer, restored *uint64) {
	t := c.tail
	if t == nil || !t.pending || ans.RequestID != t.id {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbTail))
		return
	}
	c.tail = nil
	m.disarm(c, TimerTail)
	if ref := ans.Refusal; ref != nil || ans.Result == nil {
		m.tailRefused(c, now, t, ref)
		return
	}
	r := ans.Result
	m.seeServiceTime(c, r.TailAt)
	m.decide(c, r.MailboxStreamID, t.sentAt, restored)
	m.reported(c, t.progress)
	if r.PredecessorMail {
		c.inherited.wanted = true
	}
	if t.purpose == tailConnect {
		// Live role frames go to the connected subscription only, so each held role mailbox reads
		// what it missed.
		m.readRoles(c)
	}
	if t.recheck {
		c.recheckOwed = false
		m.rechecked(c)
	} else if c.recheckOwed {
		m.sendTail(c, now, tailRecheck)
	}
	switch {
	case !c.registered:
		// The registration's answer starts the read.
	case c.replacing != "" || t.purpose == tailConnect:
		m.startRead(c)
	case t.purpose != tailHeartbeat:
		// A frame's identity check, or a refusal's recheck, that found the held identity current.
	case r.TailSeq > c.pos.ReadSeq || m.retentionDue(c):
		// Mail above the cursor that no live frame brought, a lost last republish among it, or a
		// watermark old enough for a retention gap.
		m.startRead(c)
	default:
		// The tail check is a read that found nothing above the cursor: a watermark it moves
		// handles nothing, so it is written with outcome accounted.
		if m.watermark(c, r.TailSeq, r.TailAt) {
			m.queueWrite(c, native.OutcomeAccounted)
		}
	}
}

// tailRefused takes a tail request's refusal: a context retired or unknown registers again, and a
// busy service is asked again after its interval. A request sent before the registration in force
// was admitted, as the check that goes with a registration is, can read the context's subject
// before that registration's record lands and be answered after it: in a running session its
// retired or unknown answer decides nothing of the registration in force, so the check goes again.
// At the session's end no check goes again, so the answer is taken as it stands.
func (m *Machine) tailRefused(c *contextState, now time.Time, t *tailRequest, ref *listenerwire.CatchupRefusal) {
	switch {
	case ref != nil && gone(ref.Code) && c.registered && t.admissions != c.admissions && !m.ending:
		m.sendTail(c, now, t.purpose)
	case ref != nil && gone(ref.Code):
		m.contextGone(c, now, ref)
	default:
		c.tail = &tailRequest{purpose: t.purpose}
		m.arm(c, TimerTail, now.Add(m.refusalWait(c, ref)))
	}
}

// startRead wants a catch-up read; sendRead sends it once the context can take its frames.
func (m *Machine) startRead(c *contextState) {
	if c.reading {
		return
	}
	c.reading = true
	c.gapReported, c.gapQueued = false, false
	c.gapDue = m.retentionDue(c)
}

// sendRead sends the wanted read's next attempt: from read_seq with the view's mailbox_stream_id
// before the activation point, from mailbox_seq after it. It waits until the context holds its
// identity and is registered, no tail request is in progress, and nothing is with the host or
// being written, so its cursor is the position every handled frame reached; and, for a scope
// change's new context, until the old context's last position write is durable, so the merged view
// reads the old mailbox only above every copy the old context handled.
//
// The retention gap is the attempt's to report, not the read's. The catch-up service carries it
// on the frame of that attempt's first copy above accounted_seq, or in the answer when there is
// no such copy. A new attempt after a lost frame or answer reports its gap again; one attempt
// reports it once.
func (m *Machine) sendRead(c *contextState, now time.Time) {
	if !c.reading || c.attempt != nil || c.inherited.wanted || c.inherited.attempt != nil || c.readHold || !c.subscribed || !c.registered || !c.ready() || c.tail != nil || c.predecessor != nil {
		return
	}
	if !c.idle() || len(c.notices) > 0 {
		return
	}
	req := listenerwire.CatchupCatchupRequest{RequestID: m.newRequestID()}
	var head uint64
	if c.activated() {
		head = c.pos.MailboxSeq
		req.MailboxSeq = &head
	} else {
		head = c.pos.ReadSeq
		req.MailboxStreamID = c.pos.MailboxStreamID
		req.ReadSeq = &head
	}
	c.attempt = &attempt{id: req.RequestID, head: head}
	c.gapReported, c.gapQueued = false, false
	c.gapDue = m.retentionDue(c)
	m.emit(SendCatchup{Context: c.id, Request: req})
	m.arm(c, TimerCatchup, now.Add(m.periods.CatchupAnswer))
}

// closeAttempt ends the pending attempt's frames: it takes no frame and no answer after this.
func (m *Machine) closeAttempt(c *contextState) {
	c.attempt.closed = true
	m.disarm(c, TimerCatchup)
}

func (m *Machine) catchupAnswer(c *contextState, now time.Time, ans listenerwire.CatchupCatchupAnswer) {
	a := c.attempt
	if a == nil || a.closed || ans.RequestID != a.id {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbCatchup))
		return
	}
	m.closeAttempt(c)
	ref, r := ans.Refusal, ans.Result
	switch {
	case ref != nil && gone(ref.Code):
		m.contextGone(c, now, ref)
		return
	case ref != nil || r == nil:
		c.readHold = true
		m.arm(c, TimerCatchup, now.Add(m.refusalWait(c, ref)))
		return
	}
	m.seeServiceTime(c, r.TailAt)
	if r.MailboxStreamID != c.held || (r.Gap != nil && r.Gap.Kind == native.GapKindStreamReplaced) {
		// The stream's identity changed during the read: a tail answer decides it before any
		// sequence of the new stream is used, and the read starts again after it.
		if c.tail == nil {
			m.sendTail(c, now, tailIdentity)
		}
		return
	}
	if r.BoundEnded || r.LastFrameSeq != a.head {
		// The read ended at its bound, or its last frame was lost: the next attempt starts from the
		// cursor once the frames this one accepted are handled.
		return
	}
	a.result = r
	// The answer's gap goes to the host unless this attempt already reported it before a copy
	// whose frame came first (sendRead).
	if g := r.Gap; g != nil && g.Kind == native.GapKindRetention && !c.gapReported && !c.gapQueued {
		m.queueRetentionGap(c, g.FirstSeq)
	}
}

// queueRetentionGap places a read's retention gap before the first of its accepted copies at or
// above firstSeq, so the host sees it before them.
func (m *Machine) queueRetentionGap(c *contextState, firstSeq uint64) {
	e := &entry{state: entryChained, gap: &Gap{Kind: native.GapKindRetention, MailboxStreamID: c.pos.MailboxStreamID, FirstSeq: firstSeq}}
	at := len(c.buf)
	for i, b := range c.buf {
		if b.state == entryChained && b.gap == nil && b.frame.Sequence >= firstSeq {
			at = i
			break
		}
	}
	c.buf = slices.Insert(c.buf, at, e)
	c.gapQueued = true
}

// finishRead completes a read whose every frame is handled: read_seq reaches the tail it
// captured, since the view's copies up to it are handled or excluded, and the watermark moves to
// that tail at the service's time. Either move handles nothing, so a read whose end moves either
// is written with outcome accounted, and one whose end moves neither writes nothing.
func (m *Machine) finishRead(c *contextState, r *listenerwire.CatchupFramesResult) {
	moved := r.TailSeq > c.pos.ReadSeq
	c.pos.ReadSeq = max(c.pos.ReadSeq, r.TailSeq)
	if m.watermark(c, r.TailSeq, r.TailAt) || moved {
		m.queueWrite(c, native.OutcomeAccounted)
	}
	c.reading = false
	c.gapDue, c.gapReported, c.gapQueued = false, false, false
}

// watermark moves the retention watermark to (tail, at) after a read accounted for every eligible
// copy up to tail, and says whether it moved: at is the catch-up service's time, never the host's,
// and the watermark moves at most once an hour.
func (m *Machine) watermark(c *contextState, tail uint64, at time.Time) bool {
	if at.IsZero() || tail < c.pos.AccountedSeq {
		return false
	}
	if !c.pos.AccountedAt.IsZero() && at.Before(c.pos.AccountedAt.Add(watermarkEvery)) {
		return false
	}
	c.pos.AccountedSeq, c.pos.AccountedAt = tail, at
	return true
}

// retentionDue says a read that starts now reports a retention gap: the watermark is void, or the
// latest service time already meets the service's rule.
func (m *Machine) retentionDue(c *contextState) bool {
	if c.pos.AccountedAt.IsZero() {
		return true
	}
	if c.serviceAt.IsZero() {
		return false
	}
	r := m.retention
	return !c.serviceAt.Add(r.ReadBound).Before(c.pos.AccountedAt.Add(r.Mailbox - 2*r.ClockSkew))
}

func (m *Machine) seeServiceTime(c *contextState, at time.Time) {
	if at.After(c.serviceAt) {
		c.serviceAt = at
	}
}

// register sends the next attempt of the context's registration under a new request id. The
// registration is one change: its first attempt draws its change id (changeID), and every retry,
// after a lost answer, a refusal that asks again, a failed send or a reconnect, carries the same
// one. No registration goes at the session's end or after, nor for a context a scope change stops,
// except while its retirement recovers from a retired or unknown refusal.
func (m *Machine) register(c *contextState, now time.Time) {
	if m.ending || (c.leaving() && (c.retiring == nil || !c.retiring.recovering)) {
		return
	}
	if c.reg == nil {
		c.reg = &registration{}
	}
	g := c.reg
	if g.failed != nil {
		return
	}
	g.pending = false
	if !c.subscribed {
		return
	}
	change, ok := m.changeID(c, g.change)
	if !ok {
		m.arm(c, TimerRegistration, now.Add(m.periods.Retry))
		return
	}
	g.change, g.id, g.pending = change, m.newRequestID(), true
	m.emit(SendRegistration{Context: c.id, Request: listenerwire.CatchupRegisterRequest{
		RequestID: g.id,
		Change:    g.change,
		Scope:     c.scope,
		ReadOnly:  c.readOnly,
		Projects:  slices.Clone(c.projects),
		Topics:    slices.Clone(c.topics),
	}})
	m.arm(c, TimerRegistration, now.Add(m.periods.CatchupAnswer))
}

// changeID is the change id the next attempt of a change carries: drawn, the one its first attempt
// drew, or one drawn now (Config.NewChangeID) for the first attempt. A draw that fails is counted,
// and false asks the change to draw again after Periods.Retry.
func (m *Machine) changeID(c *contextState, drawn string) (string, bool) {
	if drawn != "" {
		return drawn, true
	}
	change, err := m.newChangeID()
	if err != nil {
		m.count(c, CountChangeIDFailed, err.Error())
		return "", false
	}
	return change, true
}

func (m *Machine) registrationAnswer(c *contextState, now time.Time, ans RegistrationAnswer) {
	g := c.reg
	if g == nil || !g.pending || ans.RequestID != g.id {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbRegister))
		return
	}
	g.pending = false
	m.disarm(c, TimerRegistration)
	if ans.Err != nil {
		m.count(c, CountRefusal, refusedWord(ans.Err))
		g.failed = ans.Err
		m.endChanges(c, ans.Err)
		return
	}
	ref, r := contextRefusal(ans.Refusal), ans.Result
	if ref != nil || r == nil {
		// transfer_pending and unavailable ask for the same registration again after their
		// interval, with no gap and no delivery.
		m.arm(c, TimerRegistration, now.Add(m.refusalWait(c, ref)))
		return
	}
	c.reg = nil
	// The commit answer's watermark is the pair the service captured just before the
	// registration's record: its time is a service time.
	m.seeServiceTime(c, r.Commit.Watermark.At)
	c.notices = append(c.notices, notice{kind: noticeRegistered, reg: r})
}

// admit takes a registration in force, as its commit answer names it: registration_seq, the
// sequence of its record in ENVOY_NOTIFICATIONS, and registration_stream, the digest of the stream
// identity that record landed under, so one registration_seq under another registration_stream is
// another registration. A new one sets both and starts read_seq again at 0, since its topic set can
// admit copies below the earlier cursor, with the first watermark its answer returns and, as the
// activation point, its own registration marker: the one whose Envoy-Source-Seq is the new
// registration_seq and whose source stream hashes to registration_stream through
// native.RegistrationStream. Fan-out writes it after the registration and so above any restore's
// restored_through. The watermark is bound to mailbox_stream_id, registration_seq and
// registration_stream, so a new registration keeps none of the position's, even under an equal
// registration_seq. The context writes its position from its registration on, so a new
// registration is written at once with outcome registered: its registration_seq,
// registration_stream, read_seq 0 and its watermark, and the mailbox_seq and source pair of the
// context's earlier position, the empty pair before its first handled copy. A retry of the same
// registration keeps read_seq and writes nothing new.
func (m *Machine) admit(c *contextState, now time.Time, r *listenerwire.CatchupRegisterResult) {
	c.registered = true
	c.admissions++
	if rt := c.retiring; rt != nil {
		rt.recovering = false
	}
	if c.pos.MailboxStreamID == "" {
		c.pos.MailboxStreamID = r.MailboxStreamID
	}
	if commit := r.Commit; commit.RegistrationSeq != c.pos.RegistrationSeq || commit.RegistrationStream != c.pos.RegistrationStream {
		c.pos.RegistrationSeq, c.pos.RegistrationStream = commit.RegistrationSeq, commit.RegistrationStream
		c.pos.ReadSeq = 0
		c.pos.AccountedSeq, c.pos.AccountedAt = 0, time.Time{}
		if r.MailboxStreamID == c.pos.MailboxStreamID {
			c.pos.AccountedSeq, c.pos.AccountedAt = r.AccountedSeq, r.AccountedAt
		}
		c.act = activation{}
		m.queueWrite(c, native.OutcomeRegistered)
	}
	if c.subscribed && c.tail == nil && (c.held == "" || r.MailboxStreamID != c.pos.MailboxStreamID) {
		purpose := tailConnect
		if c.held != "" {
			purpose = tailIdentity
		}
		m.sendTail(c, now, purpose)
	}
	m.startRead(c)
}

// contextGone takes a retired or unknown context: it reports the gap, context_retired from the
// retirement record's position or context_unknown, and registers the context again with the
// follows the host holds. The read in progress ends; the registration's answer starts the next.
// A change that waits for its recheck goes again once that registration is in force.
func (m *Machine) contextGone(c *contextState, now time.Time, ref *listenerwire.CatchupRefusal) {
	m.recheckGone(c)
	if !c.registered {
		// A registration already follows an earlier such answer, or the context is leaving and
		// registers only for its retirement's recovery.
		if c.reg == nil {
			m.register(c, now)
		}
		return
	}
	c.registered = false
	gap := Gap{Kind: GapContextUnknown, MailboxStreamID: c.pos.MailboxStreamID}
	if ref.Code == listenerwire.CatchupRefusalRetired {
		gap.Kind = GapContextRetired
		if ref.RetirementSeq != nil {
			gap.RetirementSeq = *ref.RetirementSeq
		}
	}
	c.notices = append(c.notices, notice{kind: noticeGap, gap: gap})
	for i := 0; i < len(c.buf); {
		if e := c.buf[i]; e.state == entryChained && e.gap == nil {
			m.count(c, CountStaleFrame, e.frame.CatchupRequestID)
			c.remove(i)
			continue
		}
		i++
	}
	m.dropGapEntries(c)
	c.attempt = nil
	c.readHold = false
	m.disarm(c, TimerCatchup)
	m.endInherited(c)
	m.startRead(c)
	m.register(c, now)
}

func (m *Machine) requestFailed(c *contextState, now time.Time, verb listenerwire.CatchupVerb, id string) {
	retryAt := now.Add(m.periods.Retry)
	switch verb {
	case listenerwire.CatchupVerbTail:
		if t := c.tail; t != nil && t.pending && t.id == id {
			t.pending = false
			m.arm(c, TimerTail, retryAt)
			return
		}
	case listenerwire.CatchupVerbCatchup:
		if a := c.attempt; a != nil && !a.closed && a.id == id {
			m.closeAttempt(c)
			c.readHold = true
			m.arm(c, TimerCatchup, retryAt)
			return
		}
		if mb := c.roleReadOf(id); mb != nil {
			m.roleReadFailed(c, mb, retryAt)
			return
		}
	case listenerwire.CatchupVerbInherited:
		if m.inheritedFailed(c, id, retryAt) {
			return
		}
	case listenerwire.CatchupVerbRegister:
		if g := c.reg; g != nil && g.pending && g.id == id {
			g.pending = false
			m.arm(c, TimerRegistration, retryAt)
			return
		}
	case listenerwire.CatchupVerbDeadLetter:
		if m.deadLetterFailed(c, id, retryAt) {
			return
		}
	case listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow:
		if len(c.changes) > 0 {
			if ch := c.changes[0]; ch.id != "" && ch.id == id && ch.verb == verb {
				ch.id, ch.hold = "", true
				m.arm(c, TimerChange, retryAt)
				return
			}
		}
	case listenerwire.CatchupVerbRetire:
		if rt := c.retiring; rt != nil && rt.id != "" && rt.id == id {
			rt.id, rt.hold = "", true
			m.arm(c, TimerRetirement, retryAt)
			return
		}
	}
	m.count(c, CountStaleAnswer, string(verb))
}

// retryable says a refusal asks for the same request again after its interval.
func retryable(code listenerwire.CatchupRefusalCode) bool {
	switch code {
	case listenerwire.CatchupRefusalUnavailable, listenerwire.CatchupRefusalTransferPending:
		return true
	}
	return false
}

// refusalWait is the wait before a request the service refused with ref goes again: the interval
// a retry refusal asks for (retryAfter), and Periods.Heartbeat after any other refusal or an answer
// with no result, which it counts.
func (m *Machine) refusalWait(c *contextState, ref *listenerwire.CatchupRefusal) time.Duration {
	if ref != nil && retryable(ref.Code) {
		return m.retryAfter(ref)
	}
	m.count(c, CountRefusal, refusalCode(ref))
	return m.periods.Heartbeat
}

func refusalCode(ref *listenerwire.CatchupRefusal) string {
	if ref == nil {
		return "no result"
	}
	return string(ref.Code)
}
