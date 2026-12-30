package native

import (
	"encoding/json"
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
}

// HeartbeatRefusal is a refusal, with RetryAfterMs, at least 1, where its Code is unavailable and only
// there. A Code that is none of the HeartbeatRefusal constants comes from a service of a later release,
// and a session treats it as bad_request.
type HeartbeatRefusal struct {
	Code         HeartbeatRefusalCode
	RetryAfterMs uint64
}

// HeartbeatAnswer is the answer to the heartbeat that RequestID names: Presence, or Refusal. No answer
// counts as unavailable.
type HeartbeatAnswer struct {
	RequestID string
	Presence  HeartbeatPresence
	Refusal   *HeartbeatRefusal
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
}

type heartbeatResultWire struct {
	Presence HeartbeatPresence `json:"presence"`
}

type heartbeatRefusalWire struct {
	Code         HeartbeatRefusalCode `json:"code"`
	RetryAfterMs uint64               `json:"retry_after_ms,omitempty"`
}

type heartbeatAnswerWire struct {
	RequestID string                `json:"request_id"`
	Result    *heartbeatResultWire  `json:"result,omitempty"`
	Refusal   *heartbeatRefusalWire `json:"refusal,omitempty"`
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
	return request, nil
}

// EncodeHeartbeatRequest writes a heartbeat and refuses what DecodeHeartbeatRequest refuses on the
// subject of its session.
func EncodeHeartbeatRequest(request HeartbeatRequest) ([]byte, error) {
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
	raw, err := encodeRecord(wire, request.RequestID, request.End)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeHeartbeatRequest(raw, sid); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeHeartbeatAnswer reads the answer to a heartbeat and ignores a field that it does not know.
func DecodeHeartbeatAnswer(raw []byte) (HeartbeatAnswer, error) {
	r := readRecord("heartbeat answer", raw, 0)
	answer := HeartbeatAnswer{RequestID: r.requestID()}
	if r.form("an answer", "result", "refusal") == "refusal" {
		refusal := r.object("refusal", r.fields["refusal"])
		answer.Refusal = &HeartbeatRefusal{Code: HeartbeatRefusalCode(refusal.matching("code", heartbeatRefusalCodePattern.MatchString, "one lowercase word of at most 64 bytes"))}
		if answer.Refusal.Code == HeartbeatRefusalUnavailable {
			answer.Refusal.RetryAfterMs = refusal.integerWithin("retry_after_ms", 1, JSONSequenceMax)
		}
	} else {
		result := r.object("result", r.fields["result"])
		if result.decode("presence", &answer.Presence, "a string") && !slices.Contains(heartbeatPresences, answer.Presence) {
			result.fail("presence %q is none of %v", answer.Presence, heartbeatPresences)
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
	wire := heartbeatAnswerWire{RequestID: answer.RequestID}
	if answer.Presence != "" {
		wire.Result = &heartbeatResultWire{answer.Presence}
	}
	if refusal := answer.Refusal; refusal != nil {
		if !slices.Contains(heartbeatRefusalCodes, refusal.Code) {
			return nil, fmt.Errorf("native: heartbeat answer: code %q is none of %v", refusal.Code, heartbeatRefusalCodes)
		}
		if refusal.Code != HeartbeatRefusalUnavailable && refusal.RetryAfterMs != 0 {
			return nil, fmt.Errorf("native: heartbeat answer: retry_after_ms beside the code %s", refusal.Code)
		}
		wire.Refusal = &heartbeatRefusalWire{refusal.Code, refusal.RetryAfterMs}
	}
	raw, err := encodeRecord(wire, answer.RequestID, string(answer.Presence))
	if err != nil {
		return nil, err
	}
	if _, err := DecodeHeartbeatAnswer(raw); err != nil {
		return nil, err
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
