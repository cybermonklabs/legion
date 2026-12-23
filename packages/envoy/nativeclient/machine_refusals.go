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

// Permanent refusals: a copy the host must never see, a family copy native.ReadOrigin refuses, one
// whose body is no envelope, or one whose envelope names a source native.PublisherSourceAllowed
// refuses on its Envoy-Origin-Subject, takes its place in order like any copy, and goes to the
// catch-up service's dead-letter intake instead of the host. Its position moves past it, with
// outcome refused, only once an answer with a result says the dead letter is durable, so a refused
// copy is never lost in silence and never counts as handled; and it never stalls a read, since its
// frame keeps its place in the read's chain. An unavailable answer asks again after its interval,
// and an attempt with no answer within R, or one the driver could not send, asks again under a new
// request id. A refusal is sent only while the context holds the identity its frame names, so the
// sequence the service reads is the refused copy's; a new identity drops it, and the view that
// restarts under that identity meets the copy again. A role mailbox's refused copy goes to the role
// service instead, as a refusal receipt in its receipt order (machine_roles.go): only the role
// service moves a role mailbox's position, so catch-up's intake would leave the mailbox stopped at
// it.

// deadLetter is one permanent refusal: why, and for a session mailbox's copy the attempt the
// dead-letter intake has in progress. A role mailbox's copy carries its reason and detail in its
// refusal receipt, and uses neither id nor hold.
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
	if refusal := (*native.AgentInputRefusal)(nil); errors.As(err, &refusal) {
		return &deadLetter{reason: CountAgentInputRefused, detail: refusal.Case}
	}
	return &deadLetter{reason: CountAgentInputRefused, detail: deadLetterDetail(err.Error())}
}

// envelopeRefusal is the permanent refusal of a copy whose body failed to decode as an envelope
// with err.
func envelopeRefusal(err error) *deadLetter {
	return &deadLetter{reason: CountEnvelopeRefused, detail: deadLetterDetail(err.Error())}
}

// forgedSourceRefusal is the permanent refusal of a copy whose envelope names source, which
// native.PublisherSourceAllowed refuses on the copy's Envoy-Origin-Subject.
func forgedSourceRefusal(source string) *deadLetter {
	return &deadLetter{reason: CountForgedSource, detail: source}
}

// deadLetterDetail is text as a dead letter's detail holds it: valid UTF-8 with no control
// character, cut to listenerwire.CatchupDetailMaxBytes, so neither the intake nor a refusal
// receipt's decoder (whose bound, native.RoleReceiptRefusalDetailMaxBytes, is the same) refuses
// the request for its detail.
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
// connected and holds the identity the refused frame names, unless an attempt is in flight or
// waits for its retry.
func (m *Machine) sendDeadLetter(c *contextState, now time.Time) {
	it := c.item
	if it == nil || it.refusal == nil || !c.subscribed || c.held != it.frame.MailboxStreamID {
		return
	}
	d := it.refusal
	if d.id != "" || d.hold {
		return
	}
	d.id = m.newRequestID()
	m.emit(SendDeadLetter{Context: c.id, Request: listenerwire.CatchupDeadLetterRequest{
		RequestID:  d.id,
		MailboxSeq: it.frame.Sequence,
		Reason:     d.reason,
		Detail:     d.detail,
	}})
	m.arm(c, TimerDeadLetter, now.Add(m.periods.CatchupAnswer))
}

// deadLetterAnswer takes the answer of the context's dead letter's attempt in flight. Once an
// answer with a result says the dead letter is durable, the context passes the refused copy and
// writes its position with outcome refused. A retry refusal asks again after its interval; any
// other refusal, which nothing but a retry can change, is counted and asked again after
// Periods.Heartbeat, since the copy moves no position without its dead letter.
func (m *Machine) deadLetterAnswer(c *contextState, now time.Time, ans listenerwire.CatchupDeadLetterAnswer) {
	it := c.item
	if it == nil || it.refusal == nil || it.refusal.id == "" || ans.RequestID != it.refusal.id {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbDeadLetter))
		return
	}
	d := it.refusal
	d.id = ""
	m.disarm(c, TimerDeadLetter)
	ref, r := ans.Refusal, ans.Result
	switch {
	case ref == nil && r != nil:
		c.item = nil
		if m.passInherited(c, it.frame) {
			return
		}
		m.pass(c, it.frame)
		m.queueWrite(c, native.OutcomeRefused)
	default:
		d.hold = true
		m.arm(c, TimerDeadLetter, now.Add(m.refusalWait(c, ref)))
	}
}

// deadLetterFailed takes a dead letter's attempt id that the driver could not send or that lost
// its answer, and says whether it was the context's: it is asked again at retryAt.
func (m *Machine) deadLetterFailed(c *contextState, id string, retryAt time.Time) bool {
	if it := c.item; it != nil && it.refusal != nil && it.refusal.id != "" && it.refusal.id == id {
		it.refusal.id, it.refusal.hold = "", true
		m.arm(c, TimerDeadLetter, retryAt)
		return true
	}
	return false
}
