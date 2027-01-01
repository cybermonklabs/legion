package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// HeartbeatRequest is a heartbeat of one process of a session: its Presence, or End, the client
// instance id of a process that ends. A process without that id sends no End: its presence has the key
// of every other process without one, so an End could remove the presence of the next. RequestID is new
// for each try.
type HeartbeatRequest struct {
	RequestID string
	Presence  *Presence
	End       string
	Mail      *HeartbeatMailRequest
	MailFault string
}

// HeartbeatMailRequest names the highest copy at the host in each own or replaced mailbox, or has neither
// field before the first copy. MailboxID and AtHost stand together.
type HeartbeatMailRequest struct {
	MailboxID string
	AtHost    map[string]uint64
}

// HeartbeatMail is known mail or unknown mail with RetryAfterMs and optional GapsFull. ListWrite is the id
// of the list in ListSeq, empty exactly where ListSeq is nil. Newest counts from 0 in each mailbox.
// ListRead says fan-out read that number and id. Only with the library's own list and Gaps false does
// this heartbeat confirm the list stood when sent. Unknown's GapsFull means the record has no room for
// another gap, so its recorded gaps can be read and confirmed before the list is answered.
// A mailbox absent from Newest is no longer read; its number and copies not yet at the host are dropped.
type HeartbeatMail struct {
	State          string
	MailboxID      string
	LogID          string
	ListSeq        *uint64
	ListWrite      string
	ListRead       bool
	Newest         map[string]uint64
	TakenOff       map[string][]string
	Gaps           bool
	GivenAgain     bool
	ReplacesWanted bool
	RetryAfterMs   uint64
	GapsFull       bool
}

// HeartbeatRefusal is a refusal, with RetryAfterMs, at least 1, where its Code is unavailable and only
// there. A Code that is none of the HeartbeatRefusal constants comes from a service of a later release,
// and a session treats it as bad_request.
type HeartbeatRefusal struct {
	Code         HeartbeatRefusalCode
	RetryAfterMs uint64
}

// HeartbeatAnswer is the answer to the heartbeat that RequestID names: Presence, or Refusal. No answer
// counts as unavailable. MailFault leaves Presence valid and Mail nil; the library treats unreadable mail,
// including a later release's state, as unknown and waits for its next regular heartbeat.
type HeartbeatAnswer struct {
	RequestID string
	Presence  HeartbeatPresence
	Refusal   *HeartbeatRefusal
	Mail      *HeartbeatMail
	MailFault string
}

// ReadServiceRecord is what the read service writes of itself at ReadServiceKey: Since, from when it
// writes the presences without a break, and Previous, the time at which the server stored the record that
// this one rests on. A record has both, or neither where it rests on none. Since counts only if the server
// stored this record at most 90 seconds after Previous, and not before it: otherwise there was a break
// between the two, and the record counts from its own stored time, also where a replica wrote it late on a
// record from before the break. The listeners of a stack write one of their own at ListenersKey.
type ReadServiceRecord struct {
	Since    time.Time
	Previous time.Time
}

type heartbeatRequestWire struct {
	RequestID string          `json:"request_id"`
	Presence  json.RawMessage `json:"presence,omitempty"`
	End       string          `json:"end,omitempty"`
	Mail      json.RawMessage `json:"mail,omitempty"`
}

type readServiceRecordWire struct {
	Protocol int    `json:"protocol"`
	Since    string `json:"since,omitempty"`
	Previous string `json:"previous,omitempty"`
}

func (r *recordReader) requestID() string {
	id := r.matching("request_id", isRandomID, "32 lowercase hexadecimal characters")
	if r.failed() != nil {
		return ""
	}
	return id
}

func (r *recordReader) heartbeatMailRequest() *HeartbeatMailRequest {
	mail := &HeartbeatMailRequest{}
	if r.has("mailbox_id") != r.has("at_host") {
		r.fail("mail carries both mailbox_id and at_host, or neither")
	}
	if r.has("mailbox_id") {
		mail.MailboxID = r.storeID("mailbox_id")
		mail.AtHost = mailboxesOf(r, "at_host", func(members *recordReader, session string) uint64 {
			return members.integerWithin(session, 1, JSONSequenceMax)
		})
		if len(mail.AtHost) > SessionMaxMailboxes {
			r.fail("at_host names more than %d mailboxes", SessionMaxMailboxes)
		}
	}
	return mail
}

func (r *recordReader) heartbeatMail() *HeartbeatMail {
	mail := &HeartbeatMail{State: r.sessionWord("state")}
	if !slices.Contains(heartbeatMailStates, mail.State) {
		r.fail("state %q is none of known, unknown", mail.State)
	}
	switch mail.State {
	case HeartbeatMailStateUnknown:
		mail.RetryAfterMs = r.integerWithin("retry_after_ms", 1, JSONSequenceMax)
		mail.GapsFull = r.gapsFull()
	case HeartbeatMailStateKnown:
		mail.MailboxID, mail.LogID = r.storeID("mailbox_id"), r.storeID("log_id")
		if !isJSONNull(r.fields["list_seq"]) {
			seq := r.integerWithin("list_seq", 1, JSONSequenceMax)
			mail.ListSeq = &seq
		}
		if !isJSONNull(r.fields["list_write"]) {
			mail.ListWrite = r.hexID("list_write")
		}
		if isJSONNull(r.fields["list_seq"]) != isJSONNull(r.fields["list_write"]) {
			r.fail("only one of list_seq and list_write is null")
		}
		mail.ListRead = r.boolean("list_read")
		mail.Newest = mailboxesOf(r, "newest", func(newest *recordReader, session string) uint64 {
			return newest.integerWithin(session, 0, JSONSequenceMax)
		})
		mail.TakenOff = r.takenOff()
		mail.Gaps, mail.GivenAgain, mail.ReplacesWanted = r.boolean("gaps"), r.boolean("given_again"), r.boolean("replaces_wanted")
	}
	return mail
}

func (m HeartbeatMailRequest) object() *markObject {
	o := newMarkObject()
	if m.MailboxID != "" {
		o.text("mailbox_id", m.MailboxID)
	}
	if m.AtHost != nil {
		o.object("at_host", mapObject(m.AtHost, func(o *markObject, session string, seq uint64) { o.number(session, seq) }))
	}
	return o
}

func (m HeartbeatMail) object() (*markObject, error) {
	o := newMarkObject().text("state", m.State)
	switch m.State {
	case HeartbeatMailStateUnknown:
		if m.MailboxID != "" || m.LogID != "" || m.ListSeq != nil || m.ListWrite != "" || m.ListRead || m.Newest != nil || m.TakenOff != nil || m.Gaps || m.GivenAgain || m.ReplacesWanted {
			return nil, fmt.Errorf("native: heartbeat answer: known fields beside mail state unknown")
		}
		o.number("retry_after_ms", m.RetryAfterMs)
		if m.GapsFull {
			o.boolean("gaps_full", true)
		}
	case HeartbeatMailStateKnown:
		if m.RetryAfterMs != 0 {
			return nil, fmt.Errorf("native: heartbeat answer: retry_after_ms beside mail state known")
		}
		if m.GapsFull {
			return nil, fmt.Errorf("native: heartbeat answer: gaps_full beside mail state known")
		}
		o.text("mailbox_id", m.MailboxID).text("log_id", m.LogID)
		if m.ListSeq == nil {
			o.raw("list_seq", []byte("null"))
		} else {
			o.number("list_seq", *m.ListSeq)
		}
		if m.ListWrite == "" {
			o.raw("list_write", []byte("null"))
		} else {
			o.text("list_write", m.ListWrite)
		}
		o.boolean("list_read", m.ListRead).
			object("newest", mapObject(m.Newest, func(o *markObject, session string, seq uint64) { o.number(session, seq) })).
			object("taken_off", mapObject(m.TakenOff, func(o *markObject, reason string, topics []string) { o.texts(reason, topics) })).
			boolean("gaps", m.Gaps).boolean("given_again", m.GivenAgain).boolean("replaces_wanted", m.ReplacesWanted)
	}
	return o, nil
}

// DecodeHeartbeatRequest reads a heartbeat on the subject of the session sid. It ignores a field that
// it does not know, of the request and of its presence, and refuses the presence of another session.
// Beside a refusal it gives the request's id where the body has a valid one, since the answer to a
// wrong request names it.
func DecodeHeartbeatRequest(raw []byte, sid string) (HeartbeatRequest, error) {
	r := readRecord("heartbeat request", raw, 0)
	request := HeartbeatRequest{RequestID: r.requestID()}
	if err := r.failed(); err != nil {
		return HeartbeatRequest{}, err
	}
	if r.form("a request", "presence", "end") == "end" {
		request.End = r.text("end", PresenceClientInstanceIDMaxBytes, true)
	} else {
		nested := r.object("presence", r.fields["presence"])
		presence := nested.presence()
		if presence.SessionID != sid {
			nested.fail("session_id is not the session of the request's subject")
		}
		request.Presence = &presence
	}
	if err := r.failed(); err != nil {
		return HeartbeatRequest{RequestID: request.RequestID}, err
	}
	if request.Presence != nil && r.has("mail") {
		part := r.apart()
		request.Mail = part.object("mail", part.fields["mail"]).heartbeatMailRequest()
		if err := part.failed(); err != nil {
			request.Mail, request.MailFault = nil, err.Error()
		}
	}
	return request, nil
}

// EncodeHeartbeatRequest writes a heartbeat and refuses what DecodeHeartbeatRequest refuses on the
// subject of its session.
func EncodeHeartbeatRequest(request HeartbeatRequest) ([]byte, error) {
	if request.MailFault != "" || (request.Mail != nil && request.Presence == nil) || (request.Mail != nil && request.End != "") {
		return nil, fmt.Errorf("native: heartbeat request: mail fault or mail without presence")
	}
	wire := heartbeatRequestWire{RequestID: request.RequestID, End: request.End}
	var sid string
	if request.Presence != nil {
		sid = request.Presence.SessionID
		presence, err := EncodePresence(*request.Presence)
		if err != nil {
			return nil, err
		}
		wire.Presence = presence
	}
	if request.Mail != nil {
		wire.Mail = request.Mail.object().bytes()
	}
	raw, err := encodeRecord(wire, request.RequestID, request.End)
	if err != nil {
		return nil, err
	}
	if decoded, err := DecodeHeartbeatRequest(raw, sid); err != nil {
		return nil, err
	} else if decoded.MailFault != "" {
		return nil, errors.New(decoded.MailFault)
	}
	return raw, nil
}

// DecodeHeartbeatAnswer reads the answer to a heartbeat and ignores a field that it does not know.
func DecodeHeartbeatAnswer(raw []byte) (HeartbeatAnswer, error) {
	r := readRecord("heartbeat answer", raw, 0)
	answer := HeartbeatAnswer{RequestID: r.requestID()}
	if r.form("an answer", "result", "refusal") == "refusal" {
		refusal := r.object("refusal", r.fields["refusal"])
		answer.Refusal = &HeartbeatRefusal{Code: HeartbeatRefusalCode(refusal.sessionWord("code"))}
		if answer.Refusal.Code == HeartbeatRefusalUnavailable {
			answer.Refusal.RetryAfterMs = refusal.integerWithin("retry_after_ms", 1, JSONSequenceMax)
		}
	} else {
		result := r.object("result", r.fields["result"])
		if result.decode("presence", &answer.Presence, "a string") && !slices.Contains(heartbeatPresences, answer.Presence) {
			result.fail("presence %q is none of %v", answer.Presence, heartbeatPresences)
		}
		if r.failed() == nil && result.has("mail") {
			part := result.apart()
			answer.Mail = part.object("mail", part.fields["mail"]).heartbeatMail()
			if err := part.failed(); err != nil {
				answer.Mail, answer.MailFault = nil, err.Error()
			}
		}
	}
	if err := r.failed(); err != nil {
		return HeartbeatAnswer{}, err
	}
	return answer, nil
}

// EncodeHeartbeatAnswer writes the answer to a heartbeat. It refuses what DecodeHeartbeatAnswer refuses,
// a code that is none of the HeartbeatRefusal constants, and a RetryAfterMs beside another code than
// unavailable.
func EncodeHeartbeatAnswer(answer HeartbeatAnswer) ([]byte, error) {
	if answer.MailFault != "" || (answer.Mail != nil && (answer.Presence == "" || answer.Refusal != nil)) {
		return nil, fmt.Errorf("native: heartbeat answer: mail fault or mail without presence")
	}
	o := newMarkObject().text("request_id", answer.RequestID)
	if answer.Presence != "" {
		result := newMarkObject().text("presence", string(answer.Presence))
		if answer.Mail != nil {
			mail, err := answer.Mail.object()
			if err != nil {
				return nil, err
			}
			result.object("mail", mail)
		}
		o.object("result", result)
	}
	if refusal := answer.Refusal; refusal != nil {
		if !slices.Contains(heartbeatRefusalCodes, refusal.Code) {
			return nil, fmt.Errorf("native: heartbeat answer: code %q is none of %v", refusal.Code, heartbeatRefusalCodes)
		}
		if refusal.Code != HeartbeatRefusalUnavailable && refusal.RetryAfterMs != 0 {
			return nil, fmt.Errorf("native: heartbeat answer: retry_after_ms beside the code %s", refusal.Code)
		}
		reason := newMarkObject().text("code", string(refusal.Code))
		if refusal.RetryAfterMs != 0 {
			reason.number("retry_after_ms", refusal.RetryAfterMs)
		}
		o.object("refusal", reason)
	}
	raw := o.bytes()
	if decoded, err := DecodeHeartbeatAnswer(raw); err != nil {
		return nil, err
	} else if decoded.MailFault != "" {
		return nil, errors.New(decoded.MailFault)
	}
	return raw, nil
}

// DecodeReadServiceRecord reads the record that the read service keeps of itself beside the presences.
func DecodeReadServiceRecord(raw []byte) (ReadServiceRecord, error) {
	r := readRecord("read service record", raw, 0)
	r.keys([]string{"protocol"}, "since", "previous")
	r.protocol(ReadServiceProtocol)
	if r.has("since") != r.has("previous") {
		r.fail("a record carries both since and previous, or neither")
	}
	var record ReadServiceRecord
	if r.has("since") {
		record = ReadServiceRecord{Since: r.time("since"), Previous: r.time("previous")}
	}
	if err := r.failed(); err != nil {
		return ReadServiceRecord{}, err
	}
	return record, nil
}

// EncodeReadServiceRecord writes the read service's record, without a time that is zero.
func EncodeReadServiceRecord(record ReadServiceRecord) ([]byte, error) {
	wire := readServiceRecordWire{Protocol: ReadServiceProtocol}
	if !record.Since.IsZero() {
		wire.Since = canonicalTime(record.Since)
	}
	if !record.Previous.IsZero() {
		wire.Previous = canonicalTime(record.Previous)
	}
	raw, err := encodeRecord(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeReadServiceRecord(raw); err != nil {
		return nil, err
	}
	return raw, nil
}
