// Package laneaccept is the rule a reader applies to a message on a lane one publisher owns before
// it acts on it: Dispatch's lane, GitHub's lane and the Legion daemon's state lane on the
// notification stream (Notification), and the CI lane on the CI events stream (CI).
//
// A grant keeps every other user from publishing on these lanes, but not from having the server
// store a message there. Any user that may make a JetStream API request names its reply subject,
// and the server publishes the answer on it, which the stream that captures the subject stores. A
// direct get answers with a stored message of the requester's choosing, the bytes of a key the
// requester wrote, with its four direct-get headers (Nats-Stream, Nats-Sequence, Nats-Subject,
// Nats-Time-Stamp), or with no header at all when it asks for none ({"no_hdr":true}). A pull
// delivery copies a stored message, its subject and headers kept, onto the reply subject. So the
// rule takes a message only where its headers are none of the direct get's, its body is an
// envelope stored under its own topic, and its Nats-Msg-Id is the one the lane's publisher puts on
// that envelope (MsgID), or that id's republish (RepublishMsgID). A forged body has no such id: a
// direct get with headers carries the direct-get headers, and one with no_hdr carries no id. A copy
// a pull delivery made of a genuine message passes the rule, since it is that message: each reader
// applies a fact at most once by the fact's own key.
//
// ClickHouse's readers of these lanes live outside this repository and apply the same rule.
package laneaccept

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Reason is why a reader took a message or left it: OK, or the first rule the message broke.
type Reason string

const (
	// OK is a message the reader applies.
	OK Reason = "ok"
	// DirectGetHeader is a message carrying a header only a direct get's answer carries.
	DirectGetHeader Reason = "direct_get_header"
	// NotAnEnvelope is a body that does not decode as an envelope naming its topic (CI: an
	// envelope on the CI lane naming its source event).
	NotAnEnvelope Reason = "not_an_envelope"
	// MsgIDMismatch is a message whose Nats-Msg-Id is not its publisher's id for its envelope.
	MsgIDMismatch Reason = "msg_id"
	// Subject is a message stored under a subject other than its envelope's topic (CI: off the
	// CI lane).
	Subject Reason = "subject"
)

// DroppedMetric is the counter every Go reader of these lanes counts a refused message on, labelled
// reader and reason (a Reason other than OK). Dispatch and the listener each register it once on
// their process's registry.
const DroppedMetric = "envoy_notification_dropped_total"

// directGetHeaders are the headers nats-server adds to a direct get's answer and no publish of a
// lane carries.
var directGetHeaders = [...]string{"Nats-Stream", "Nats-Sequence", "Nats-Subject", "Nats-Time-Stamp"}

// The lanes Notification covers. The bus names Dispatch's lane (bus.DispatchTopicPrefix), which this
// package cannot import, since the bus imports this one; the test holds the two equal.
const (
	dispatchLane     = "notifications.dispatch."
	legionLane       = "notifications.legion."
	legionStateToken = ".state"
	republishInfix   = ".republish."
)

// Covers reports whether subject is on a lane Notification judges: Dispatch's lane, GitHub's lane,
// or a Legion daemon's state lane (contracts.LegionStateSubject). Every other notification subject
// has publishers that may store a copy away from its topic, a role forward on an agent subject
// among them, so a reader that reads them as well applies the rule to these alone.
func Covers(subject string) bool {
	if strings.HasPrefix(subject, dispatchLane) || strings.HasPrefix(subject, contracts.GithubTopicPrefix) {
		return true
	}
	token, ok := strings.CutPrefix(subject, legionLane)
	if !ok {
		return false
	}
	token, ok = strings.CutSuffix(token, legionStateToken)
	return ok && token != "" && !strings.Contains(token, ".")
}

// Notification judges a message the notification stream stored under subject, with header and
// data: OK, and its envelope, for a message whose headers hold none of a direct get's, whose body
// decodes as an envelope whose topic is subject, and whose Nats-Msg-Id is MsgID of that envelope
// or RepublishMsgID of it. Any other message is the first Reason it breaks, with its envelope
// where its body decoded. A reader of a lane Covers names applies only OK messages and
// acknowledges the rest without applying them.
func Notification(subject string, header nats.Header, data []byte) (listenerwire.Envelope, Reason) {
	if directGet(header) {
		return listenerwire.Envelope{}, DirectGetHeader
	}
	var envelope listenerwire.Envelope
	if json.Unmarshal(data, &envelope) != nil || envelope.Topic == "" {
		return listenerwire.Envelope{}, NotAnEnvelope
	}
	if envelope.Topic != subject {
		return envelope, Subject
	}
	if !publishedAs(header.Get(nats.MsgIdHdr), MsgID(envelope)) {
		return envelope, MsgIDMismatch
	}
	return envelope, OK
}

// CI judges a message the CI events stream stored under subject: OK for one stored under
// contracts.CITopicPrefix, whose headers hold none of a direct get's, whose body decodes as an
// envelope with its topic under that prefix and a source event id, and whose Nats-Msg-Id is that
// source event id or RepublishMsgID of it, the id every publisher of the lane sets.
func CI(subject string, header nats.Header, data []byte) (listenerwire.Envelope, Reason) {
	if directGet(header) {
		return listenerwire.Envelope{}, DirectGetHeader
	}
	if !strings.HasPrefix(subject, contracts.CITopicPrefix) {
		return listenerwire.Envelope{}, Subject
	}
	var envelope listenerwire.Envelope
	if json.Unmarshal(data, &envelope) != nil || !strings.HasPrefix(envelope.Topic, contracts.CITopicPrefix) || envelope.SourceEventID == "" {
		return listenerwire.Envelope{}, NotAnEnvelope
	}
	if !publishedAs(header.Get(nats.MsgIdHdr), envelope.SourceEventID) {
		return envelope, MsgIDMismatch
	}
	return envelope, OK
}

// MsgID is the Nats-Msg-Id a publish of item on its own topic carries: the dedupe key and the topic
// for a key that names its event (DedupeKeyNamesTheUpstreamEvent), so every copy of that event on
// that topic is one message to the stream, and otherwise the event id and the topic, so only a
// repeated send of this envelope is. An envelope with neither has none, and is sent once. It is
// the bus's id for every publish of an envelope on its own topic (bus.envelopeMsgID), which sends
// a delivery exception, a distinct report each time, under none.
func MsgID(item listenerwire.Envelope) string {
	if DedupeKeyNamesTheUpstreamEvent(item) {
		return item.DedupeKey + ":" + item.Topic
	}
	if strings.TrimSpace(item.EventID) == "" {
		return ""
	}
	return item.EventID + ":" + item.Topic
}

// RepublishMsgID is the id a publisher republishes its envelope under when the stream answered its
// publish under msgID as a duplicate of a copy at sequence seq that is not its own: a copy another
// user stored under that id to have the stream drop the publish. Each planted copy has a sequence
// of its own, so a republish id is never one the stream already holds by the same plant.
func RepublishMsgID(msgID string, seq uint64) string {
	return msgID + republishInfix + strconv.FormatUint(seq, 10)
}

// RepublishOf is the id a republish message id names: msgID is <id>.republish.<seq>, with id not
// empty and seq a positive decimal integer as strconv writes it, nothing after it. Only the last
// suffix is taken off, so a republish of a republish names the first republish. It is the inverse
// of RepublishMsgID, and the grammar Dispatch's CI intake reads the CI lane's republish by.
func RepublishOf(msgID string) (string, bool) {
	at := strings.LastIndex(msgID, republishInfix)
	if at <= 0 {
		return "", false
	}
	seq := msgID[at+len(republishInfix):]
	n, err := strconv.ParseUint(seq, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != seq {
		return "", false
	}
	return msgID[:at], true
}

// publishedAs reports whether a message's Nats-Msg-Id id is want or a republish of it
// (RepublishOf). An empty want is no id at all, which no message is taken under.
func publishedAs(id, want string) bool {
	if want == "" {
		return false
	}
	if id == want {
		return true
	}
	of, ok := RepublishOf(id)
	return ok && of == want
}

func directGet(header nats.Header) bool {
	for _, name := range directGetHeaders {
		if header.Get(name) != "" {
			return true
		}
	}
	return false
}

var mintedDedupeKey = regexp.MustCompile(contracts.MintedDedupeKeyPattern)

// DedupeKeyNamesTheUpstreamEvent reports whether an envelope's dedupe key names its event, so that a
// second envelope carrying it is the same event arriving again and the stream may drop it. It is
// dedupeKeyNamesItsEvent in packages/contracts, which every core-NATS host asks too: for Dispatch the
// idempotency key Dispatch supplies; for a webhook source the key the normalizers mint, the source
// plus the upstream's own delivery id, which the envelope also carries as SourceEventID; and a key
// minted once for its message by the listener or the shared transport
// (contracts.MintedDedupeKeyPattern), which only a re-send of that message repeats. The source name
// alone is not enough, because other producers publish under these names with keys of their own
// shape that two distinct events can share (TestMCPBridge_TwoEventsSharingADedupeKeyBothLand). A
// deliberate replay inside the stream's 72-hour duplicate window is therefore stored once unless it
// carries a new key. Storing is all the MsgId decides: a core-NATS subscriber is handed the replay
// anyway and recognises it by its dedupe key (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts).
func DedupeKeyNamesTheUpstreamEvent(item listenerwire.Envelope) bool {
	if item.Source == "dispatch" || mintedDedupeKey.MatchString(item.DedupeKey) {
		return true
	}
	switch item.Source {
	case "github", "slack":
		return item.SourceEventID != "" && item.DedupeKey == item.Source+"."+item.SourceEventID
	default:
		return false
	}
}
