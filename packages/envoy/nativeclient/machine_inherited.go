package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Predecessor mail: a tail answer whose predecessor_mail is true makes the context send an inherited
// read, before or after its activation alike. Its frames are catch-up frames of that pending request
// that name a predecessor's mailbox; only its answer names the predecessors it covered, so they wait
// in the live buffer, identity decided as every frame's is, until the answer comes. Then each must
// pass native.AcceptFrameMailbox for the pending request and the request's Nats-Last-Sequence chain,
// which starts at 0 since the request names no cursor, and each covered predecessor's last frame
// must be the last sequence the answer says it sent: a break or a missing last frame asks again
// under a new request id. A page larger than the live buffer keeps the prefix the buffer holds and
// drops the rest; once the answer covers that prefix and the host has it, the next attempt asks for
// the same page again, from the progress the prefix reported, after Periods.Retry where the prefix
// moved none and so comes again. The copies go to the host one at a
// time in the order they came, a refused one to the dead-letter intake and a retention gap item as
// a retention gap report of its predecessor's mailbox. A retention gap on a copy's own frame is
// reported the same way, before that copy. A predecessor's completed prefix advances
// when the host's durable record holds a copy, the intake acknowledges its refusal, the host
// answers its gap report, or an explicit bad_request or copy_not_found excludes the copy. Exclusion
// reports progress without a handled/refused record and never passes unprocessed or pending work.
// Predecessor progress is its own: no predecessor's sequence moves read_seq, mailbox_seq or any
// position write, and catch-up, never the library, writes the progress key. The next tail check or
// inherited read reports the progress made since the last report that an answer took; one lost on a
// restart costs a repeat, which the host answers already-applied.

// inheritedState is a context's predecessor mail: wanted while a tail answer offered it or a page
// named the predecessor to go on from (from), hold while its next attempt waits for a retry, the
// progress not yet reported in a request an answer took, the attempt in progress, and the last copy
// whose gap the host was told, which a read asked again can send with its gap once more.
type inheritedState struct {
	wanted   bool
	hold     bool
	from     string
	progress native.ProgressReport
	attempt  *inheritedAttempt
	told     gapPlace
}

// gapPlace is the predecessor's copy whose frame carried a retention gap: its stream, mailbox and
// sequence.
type gapPlace struct {
	stream  string
	subject string
	seq     uint64
}

// inheritedAttempt is one inherited read: its request, the pending request its frames are accepted
// for, whose Covered its answer fills, the answer, its chain head, validated once the answer and the
// frames agree, truncated once the live buffer could hold no more of its frames, and moved once one
// of its frames moved a predecessor's progress, which a tail check can report before the page ends.
type inheritedAttempt struct {
	request   listenerwire.CatchupInheritedRequest
	pending   native.PendingCatchupRequest
	result    *listenerwire.CatchupInheritedResult
	head      uint64
	validated bool
	truncated bool
	moved     bool
}

// inheritedFrame says f is a catch-up frame of the inherited read whose answer is still to be
// matched with its frames.
func (c *contextState) inheritedFrame(f *native.Frame) bool {
	a := c.inherited.attempt
	return a != nil && !a.validated && f.Kind == native.FrameKindCatchup && f.CatchupRequestID == a.request.Request
}

// sendInherited sends the next inherited read once the context could send a catch-up read: never
// beside a read of its own, so the host takes one read's copies at a time.
func (m *Machine) sendInherited(c *contextState, now time.Time) {
	i := &c.inherited
	if !i.wanted || i.hold || i.attempt != nil || c.attempt != nil || !c.subscribed || !c.registered || !c.ready() || c.tail != nil || c.predecessor != nil {
		return
	}
	if !c.idle() || len(c.notices) > 0 {
		return
	}
	req := listenerwire.CatchupInheritedRequest{Request: m.newRequestID(), Progress: slices.Clone(i.progress), From: i.from}
	i.attempt = &inheritedAttempt{request: req, pending: native.PendingCatchupRequest{Kind: native.CatchupRequestInheritedRead, Request: req.Request}}
	m.emit(SendInherited{Context: c.id, Request: req})
	m.arm(c, TimerInherited, now.Add(m.periods.CatchupAnswer))
}

func (m *Machine) inheritedAnswer(c *contextState, now time.Time, ans listenerwire.CatchupInheritedAnswer) {
	a := c.inherited.attempt
	if a == nil || a.result != nil || ans.RequestID != a.request.Request {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbInherited))
		return
	}
	if ref := ans.Refusal; ref != nil || ans.Result == nil {
		m.endInherited(c)
		if ref != nil && gone(ref.Code) {
			m.contextGone(c, now, ref)
			return
		}
		c.inherited.hold = true
		m.arm(c, TimerInherited, now.Add(m.refusalWait(c, ref)))
		return
	}
	m.disarm(c, TimerInherited)
	m.reported(c, a.request.Progress)
	a.result = ans.Result
	for _, p := range ans.Result.Covered {
		a.pending.Covered = append(a.pending.Covered, p.Session)
	}
}

// reported takes out of the progress each entry that sent, a report an answer took, already holds.
func (m *Machine) reported(c *contextState, sent native.ProgressReport) {
	c.inherited.progress = slices.DeleteFunc(c.inherited.progress, func(p native.PredecessorSeq) bool {
		return slices.ContainsFunc(sent, func(r native.PredecessorSeq) bool { return r.Session == p.Session && r.LastSeq >= p.LastSeq })
	})
}

// endInherited ends the inherited read in progress and drops the frames it took: the next attempt,
// under a new request id, starts from the progress catch-up stores.
func (m *Machine) endInherited(c *contextState) {
	a := c.inherited.attempt
	if a == nil {
		return
	}
	m.tellWithheld(c)
	for i := 0; i < len(c.buf); {
		if e := c.buf[i]; e.gap == nil && e.frame.CatchupRequestID == a.request.Request {
			c.remove(i)
			continue
		}
		i++
	}
	c.inherited.attempt = nil
	m.disarm(c, TimerInherited)
}

// inheritedFailed takes an inherited read the driver could not send or that lost its answer, and
// says whether it was the context's: it is asked again at retryAt.
func (m *Machine) inheritedFailed(c *contextState, id string, retryAt time.Time) bool {
	a := c.inherited.attempt
	if a == nil || a.result != nil || a.request.Request != id {
		return false
	}
	m.endInherited(c)
	c.inherited.hold = true
	m.arm(c, TimerInherited, retryAt)
	return true
}

// inheritedTimer is the end of an attempt's wait for its answer, R, or of a retry's wait.
func (m *Machine) inheritedTimer(c *contextState) {
	if a := c.inherited.attempt; a != nil && a.result == nil {
		m.endInherited(c)
	}
	c.inherited.hold = false
}

// chainInherited applies the frame-acceptance rule for the pending inherited read and its chain to
// frame e, once the answer names what the read covered. It says whether e stays, and ends the
// attempt on a break.
func (m *Machine) chainInherited(c *contextState, e *entry) bool {
	a := c.inherited.attempt
	if !native.AcceptFrameMailbox(e.frame, native.FrameAcceptanceContext{Session: m.session, Pending: &a.pending}) {
		m.count(c, CountWrongMailbox, e.frame.Subject)
		return false
	}
	if e.frame.LastSequence != a.head {
		m.count(c, CountChainBreak, a.request.Request)
		m.endInherited(c)
		return false
	}
	a.head = e.frame.Sequence
	e.state = entryInherited
	return true
}

// validateInherited matches an answered inherited read with its frames once each is routed: every
// predecessor's copies in stream order, none past the last sequence the answer says it sent, and,
// unless the buffer truncated the page, each covered predecessor's last frame that sequence. A
// frame that never came is a break, which asks again.
func (m *Machine) validateInherited(c *contextState) {
	a := c.inherited.attempt
	if a == nil || a.result == nil || a.validated || !c.ready() {
		return
	}
	last := map[string]uint64{}
	for _, e := range c.buf {
		if e.gap != nil || e.frame.CatchupRequestID != a.request.Request {
			continue
		}
		if e.state != entryInherited {
			return
		}
		if e.frame.Sequence <= last[e.frame.MailboxSession] {
			m.count(c, CountChainBreak, a.request.Request)
			m.endInherited(c)
			return
		}
		last[e.frame.MailboxSession] = e.frame.Sequence
	}
	for _, p := range a.result.Covered {
		if last[p.Session] > p.LastSeq || (!a.truncated && last[p.Session] != p.LastSeq) {
			m.count(c, CountChainBreak, a.request.Request)
			m.endInherited(c)
			return
		}
	}
	a.validated = true
}

// nextInherited takes the next copy of a validated inherited read, and once none is left ends the
// read, wanting the next page when the answer named the predecessor to go on from, or the same page
// again when the buffer truncated it, after Periods.Retry where it moved no progress.
func (m *Machine) nextInherited(c *contextState, now time.Time) bool {
	a := c.inherited.attempt
	if a == nil || !a.validated {
		return false
	}
	if i := c.first(entryInherited); i >= 0 {
		e := c.buf[i]
		if m.reportInheritedGap(c, &e.frame) {
			return true
		}
		c.remove(i)
		m.handle(c, e)
		return true
	}
	m.endInherited(c)
	if a.truncated {
		c.inherited.from = a.request.From
		c.inherited.wanted = true
		if !a.moved {
			c.inherited.hold = true
			m.arm(c, TimerInherited, now.Add(m.periods.Retry))
		}
		return true
	}
	c.inherited.from = a.result.Next
	c.inherited.wanted = a.result.Next != ""
	return true
}

// reportInheritedGap reports the retention gap before the predecessor's copy frame f carries, and
// says whether it did: the copy stays buffered behind the report. The report has a gap item's form,
// since catch-up can send one gap either way and the host keys both alike.
func (m *Machine) reportInheritedGap(c *contextState, f *native.Frame) bool {
	if f.GapBefore == nil {
		return false
	}
	g := Gap{Kind: f.GapBefore.Kind, MailboxStreamID: f.MailboxStreamID, MailboxSubject: f.Subject, MailboxSeq: f.Sequence}
	at := gapPlace{stream: g.MailboxStreamID, subject: g.MailboxSubject, seq: g.MailboxSeq}
	if c.inherited.told == at {
		return false
	}
	c.inherited.told = at
	m.reportGap(c, g, nil)
	return true
}

// ofPredecessor says frame f names a predecessor's mailbox: such a frame moves no position of the
// context's own.
func (m *Machine) ofPredecessor(f *native.Frame) bool {
	return f.Mailbox == native.MailboxKindSession && f.MailboxSession != m.session
}

// passInherited moves the progress through the predecessor whose mailbox frame f names, and says
// whether f was a predecessor's (ofPredecessor). A copy of a stream the context no longer reads,
// which the host can finish after a tail answer named a new identity, reports no progress.
func (m *Machine) passInherited(c *contextState, f *native.Frame) bool {
	if f == nil || !m.ofPredecessor(f) {
		return false
	}
	if c.replacing != "" || f.MailboxStreamID != c.pos.MailboxStreamID {
		return true
	}
	if a := c.inherited.attempt; a != nil {
		a.moved = true
	}
	for i, p := range c.inherited.progress {
		if p.Session == f.MailboxSession {
			c.inherited.progress[i].LastSeq = max(p.LastSeq, f.Sequence)
			return true
		}
	}
	c.inherited.progress = append(c.inherited.progress, native.PredecessorSeq{Session: f.MailboxSession, LastSeq: f.Sequence})
	return true
}

// tailProgress is the progress a tail check carries: none for an empty report.
func tailProgress(report native.ProgressReport) *listenerwire.CatchupProgressReport {
	if len(report) == 0 {
		return nil
	}
	progress := listenerwire.CatchupProgressReport(slices.Clone(report))
	return &progress
}
