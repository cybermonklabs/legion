package nativeclient

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Permanent refusals: a copy the host must never see, a family copy native.ReadOrigin refuses or
// one whose body is no envelope, takes its place in order like any copy, and goes to the catch-up
// service's dead-letter intake instead of the host. Its position moves past it, with outcome
// refused, only once an answer with a result says the dead letter is durable, so a refused copy is
// never lost in silence and never counts as handled; and it never stalls a read, since its frame
// keeps its place in the read's chain. An unavailable answer asks again after its interval, and an
// attempt with no answer within R, or one the driver could not send, asks again under a new request
// id. A role mailbox's refused copy waits the same way before its mailbox passes it and queues its
// receipt (machine_roles.go). A refusal is sent only while the context holds the identity its frame
// names, so the sequence the service reads is the refused copy's; a new identity drops it, and the
// view that restarts under that identity meets the copy again.

// deadLetter is one permanent refusal: why, and the attempt the dead-letter intake has in
// progress.
type deadLetter struct {
	reason, detail string
	// id is the request id of the attempt in flight, "" while none is; hold says the next attempt
	// waits for its timer.
	id   string
	hold bool
}

// wake lets the next attempt go: the one in flight is lost, or the wait for a retry is over.
func (d *deadLetter) wake() {
	d.id, d.hold = "", false
}

// originRefusal is the permanent refusal of a copy whose origin native.ReadOrigin refused with
// err: agent_input_refused with its case.
func originRefusal(err error) *deadLetter {
	d := &deadLetter{reason: CountAgentInputRefused, detail: deadLetterDetail(err.Error())}
	if refusal := (*native.AgentInputRefusal)(nil); errors.As(err, &refusal) {
		d.detail = refusal.Case
	}
	return d
}

// envelopeRefusal is the permanent refusal of a copy whose body failed to decode as an envelope
// with err.
func envelopeRefusal(err error) *deadLetter {
	return &deadLetter{reason: CountEnvelopeRefused, detail: deadLetterDetail(err.Error())}
}

// deadLetterDetail is text as a dead letter's detail holds it: valid UTF-8 with no control
// character, cut to listenerwire.CatchupDetailMaxBytes, so the intake never refuses the request
// for its detail.
func deadLetterDetail(s string) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, string(utf8.RuneError)) {
		if unicode.IsControl(r) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > listenerwire.CatchupDetailMaxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// refuse takes the refused copy of frame e in place of a host delivery: the context's item is now
// its dead letter, which pump sends.
func (m *Machine) refuse(c *contextState, e *entry) {
	m.count(c, e.refusal.reason, e.refusal.detail)
	c.item = &item{frame: &e.frame, refusal: e.refusal}
}

// sendDeadLetter sends the next attempt of the context's dead letter, once the context is
// connected and holds the identity the refused frame names.
func (m *Machine) sendDeadLetter(c *contextState, now time.Time) {
	it := c.item
	if it == nil || it.refusal == nil || !c.subscribed || c.held != it.frame.MailboxStreamID {
		return
	}
	m.sendRefusal(c, it.refusal, it.frame.Sequence, Timer{Kind: TimerDeadLetter, Context: c.id}, now)
}

// sendRefusal sends refusal d of the copy at mailbox sequence seq, whose timer is t, unless an
// attempt is in flight or waits for its retry.
func (m *Machine) sendRefusal(c *contextState, d *deadLetter, seq uint64, t Timer, now time.Time) {
	if d.id != "" || d.hold {
		return
	}
	d.id = m.newRequestID()
	m.emit(SendDeadLetter{Context: c.id, Request: listenerwire.CatchupDeadLetterRequest{
		RequestID:  d.id,
		MailboxSeq: seq,
		Reason:     d.reason,
		Detail:     d.detail,
	}})
	m.armTimer(t, now.Add(m.periods.CatchupAnswer))
}

// deadLetterAnswer takes the answer of a dead letter of the context's or of one of its role
// mailboxes. Once the dead letter is durable the context passes the refused copy and writes its
// position with outcome refused.
func (m *Machine) deadLetterAnswer(c *contextState, now time.Time, ans listenerwire.CatchupDeadLetterAnswer) {
	if mb := c.roleRefusalOf(ans.RequestID); mb != nil {
		m.roleDeadLetterAnswer(c, mb, now, ans)
		return
	}
	it := c.item
	if it == nil || it.refusal == nil || it.refusal.id == "" || ans.RequestID != it.refusal.id {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbDeadLetter))
		return
	}
	if !m.deadLettered(c, it.refusal, Timer{Kind: TimerDeadLetter, Context: c.id}, now, ans) {
		return
	}
	c.item = nil
	m.pass(c, it.frame)
	m.queueWrite(c, native.OutcomeRefused)
}

// deadLettered takes the answer ans of refusal d's attempt in flight, whose timer is t, and says
// whether it holds a result: the dead letter is durable. A retry refusal asks again after its
// interval; any other refusal, which nothing but a retry can change, is counted and asked again
// after Periods.Heartbeat, since the copy moves no position without its dead letter.
func (m *Machine) deadLettered(c *contextState, d *deadLetter, t Timer, now time.Time, ans listenerwire.CatchupDeadLetterAnswer) bool {
	d.id = ""
	m.disarmTimer(t)
	ref, r := ans.Refusal, ans.Result
	switch {
	case ref == nil && r != nil:
		return true
	case ref != nil && retryable(ref.Code):
		d.hold = true
		m.armTimer(t, now.Add(m.retryAfter(ref)))
	default:
		m.count(c, CountRefusal, refusalCode(ref))
		d.hold = true
		m.armTimer(t, now.Add(m.periods.Heartbeat))
	}
	return false
}

// deadLetterFailed takes a dead letter's attempt id that the driver could not send or that lost
// its answer, and says whether it was one: it is asked again at retryAt.
func (m *Machine) deadLetterFailed(c *contextState, id string, retryAt time.Time) bool {
	if mb := c.roleRefusalOf(id); mb != nil {
		mb.item.refusal.id, mb.item.refusal.hold = "", true
		m.armTimer(mb.timer(c, TimerDeadLetter), retryAt)
		return true
	}
	if it := c.item; it != nil && it.refusal != nil && it.refusal.id != "" && it.refusal.id == id {
		it.refusal.id, it.refusal.hold = "", true
		m.arm(c, TimerDeadLetter, retryAt)
		return true
	}
	return false
}
