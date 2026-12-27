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

type deadLetter struct {
	reason, detail string
	id             string
	hold           bool
}

func (d *deadLetter) wake() {
	d.id, d.hold = "", false
}

func originRefusal(err error) *deadLetter {
	if refusal := (*native.AgentInputRefusal)(nil); errors.As(err, &refusal) {
		return &deadLetter{reason: CountAgentInputRefused, detail: refusal.Case}
	}
	return &deadLetter{reason: CountAgentInputRefused, detail: deadLetterDetail(err.Error())}
}

func envelopeRefusal(err error) *deadLetter {
	return &deadLetter{reason: CountEnvelopeRefused, detail: deadLetterDetail(err.Error())}
}

func forgedSourceRefusal(source string) *deadLetter {
	return &deadLetter{reason: CountForgedSource, detail: source}
}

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

func (m *Machine) refuse(c *contextState, e *entry) {
	m.count(c, e.refusal.reason, e.refusal.detail)
	c.item = &item{frame: &e.frame, refusal: e.refusal}
}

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
		outcome := native.OutcomeRefused
		if d.reason == native.UnopenedReason {
			outcome = native.OutcomeGap
		}
		m.queueWrite(c, outcome)
	case ref == nil || retryable(ref.Code):
		d.hold = true
		m.arm(c, TimerDeadLetter, now.Add(m.refusalWait(c, ref)))
	case gone(ref.Code):
		c.item = nil
		m.endRead(c)
		m.contextGone(c, now, ref)
	case ref.Code == listenerwire.CatchupRefusalBadRequest || ref.Code == listenerwire.CatchupRefusalCopyNotFound:
		c.item = nil
		m.count(c, CountDeadLetterRefused, string(ref.Code))
		m.tellDeadLetterRefused(c, it, ref.Code, false)
		if m.passInherited(c, it.frame) {
			return
		}
		m.passWork(c, it.frame)
		m.queueWrite(c, native.OutcomeAccounted)
	default:
		d.hold = true
		m.count(c, CountDeadLetterRefused, string(ref.Code))
		f := it.frame
		key := storedCopyKey{stream: f.MailboxStreamID, subject: f.Subject, seq: f.Sequence}
		if _, told := c.unexpectedDeadLetters[key]; !told {
			if c.unexpectedDeadLetters == nil {
				c.unexpectedDeadLetters = make(map[storedCopyKey]struct{})
			}
			c.unexpectedDeadLetters[key] = struct{}{}
			m.tellDeadLetterRefused(c, it, ref.Code, true)
		}
		m.arm(c, TimerDeadLetter, now.Add(m.periods.Heartbeat))
	}
}

func (m *Machine) tellDeadLetterRefused(c *contextState, it *item, code listenerwire.CatchupRefusalCode, retrying bool) {
	f := it.frame
	m.emit(DeadLetterRefused{
		Context:           c.id,
		MailboxSubject:    f.Subject,
		MailboxSeq:        f.Sequence,
		MailboxStreamID:   f.MailboxStreamID,
		PublicationDigest: f.Item.Copy.PublicationDigest,
		Reason:            it.refusal.reason,
		Detail:            it.refusal.detail,
		Code:              code,
		Retrying:          retrying,
	})
}

func (m *Machine) deadLetterFailed(c *contextState, id string, retryAt time.Time) bool {
	if it := c.item; it != nil && it.refusal != nil && it.refusal.id != "" && it.refusal.id == id {
		it.refusal.id, it.refusal.hold = "", true
		m.arm(c, TimerDeadLetter, retryAt)
		return true
	}
	return false
}
