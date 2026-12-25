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
// outcome refused, only once an answer with a result says the dead letter is durable, so it never
// counts as handled; and it never stalls a read, since its frame keeps its place in the read's
// chain. An unavailable answer asks again after its interval, and an attempt with no answer within
// R, or one the driver could not send, asks again under a new request id. A refusal of the dead
// letter that no retry can change, such as copy_not_found for a copy that has left the stream, ends
// the wait with no record, since asking again would keep every later copy of the context from the
// host for good: the copy is counted and told to the driver (DeadLetterRefused), so it is not lost
// in silence, and no position is written for it. Each request names the identity its frame carried,
// in which the copy's sequence counts, and goes only while the context holds that identity: a new
// one ends the refusal with no outcome, since the position has not passed the copy, and the view
// that restarts under it meets the copy again. A role mailbox's refused copy goes to the role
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

// deadLetterRequest is attempt id of the dead letter of refused frame f. Its stored time is the
// frame's to the nanosecond, since catch-up takes a request that names another as one of another copy.
func deadLetterRequest(id string, f *native.Frame, d *deadLetter) listenerwire.CatchupDeadLetterRequest {
	return listenerwire.CatchupDeadLetterRequest{
		RequestID:       id,
		MailboxStreamID: f.MailboxStreamID,
		MailboxSeq:      f.Sequence,
		StoredAt:        f.StoredAt(),
		Reason:          d.reason,
		Detail:          d.detail,
	}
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
	m.emit(SendDeadLetter{Context: c.id, Request: deadLetterRequest(d.id, it.frame, d)})
	m.arm(c, TimerDeadLetter, now.Add(m.periods.CatchupAnswer))
}

// deadLetterAnswer takes the answer of the context's dead letter's attempt in flight. Once an
// answer with a result says the dead letter is durable, the context passes the refused copy and
// writes its position with outcome refused. An own copy moves mailbox_seq before activation too,
// while the source pair stays unchanged. A retry refusal, or an answer with neither result nor
// refusal, asks again after its wait. A retired or unknown refusal speaks of the context, whose
// registration catch-up reads before it takes a predecessor's copy, and not of the copy: the
// context's reads end and the tail check decides, as for a read refused so (contextGone), and the
// next read brings the copy again. Any other refusal ends the refusal of the copy (loseDeadLetter).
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
		m.passWork(c, it.frame)
		m.queueWrite(c, native.OutcomeRefused)
	case ref == nil || retryable(ref.Code):
		d.hold = true
		m.arm(c, TimerDeadLetter, now.Add(m.refusalWait(c, ref)))
	case gone(ref.Code):
		c.item = nil
		m.endRead(c)
		m.contextGone(c, now, ref)
	default:
		c.item = nil
		m.loseDeadLetter(c, it, ref.Code)
	}
}

// loseDeadLetter goes on past refused copy it, whose dead letter catch-up refused with code for
// good. The context passes a copy of its own view in memory alone, so its reads and its live copies
// go on from it, and its next position write carries the stored position past it; until then a
// restart meets the copy again where the stream still holds it. Explicit bad_request and
// copy_not_found answers pass a predecessor's completed prefix as excluded, without a receipt.
func (m *Machine) loseDeadLetter(c *contextState, it *item, code listenerwire.CatchupRefusalCode) {
	f := it.frame
	m.count(c, CountDeadLetterRefused, string(code))
	m.emit(DeadLetterRefused{
		Context:           c.id,
		MailboxSubject:    f.Subject,
		MailboxSeq:        f.Sequence,
		MailboxStreamID:   f.MailboxStreamID,
		PublicationDigest: f.Item.Copy.PublicationDigest,
		Reason:            it.refusal.reason,
		Detail:            it.refusal.detail,
		Code:              code,
	})
	if code == listenerwire.CatchupRefusalBadRequest || code == listenerwire.CatchupRefusalCopyNotFound {
		if m.passInherited(c, f) {
			return
		}
	}
	if !m.ofPredecessor(f) {
		m.pass(c, f)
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
