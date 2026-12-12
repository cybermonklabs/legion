package envoyload

// ack_tap.go is the acknowledgement tap (COUNTERS.md, "Outside samples", the row "Service-durable
// acknowledgements and terminal ends", and "Open receipts"). One harness connection subscribes to
// $JS.ACK.ENVOY_NOTIFICATIONS.> and to $JS.EVENT.ADVISORY.CONSUMER.>, never to
// $JS.EVENT.ADVISORY.API, before any measured process starts, and keeps every message it takes.
// The same readers read the live record and the spike's captures (ack-copies.wire,
// consumer-advisories.wire): AckFromFrame and AdvisoryFromFrame keep each message's provenance,
// and ObserveAcks gives H9 each acknowledgement counted by durable and kind for every consumer
// that is no session's, with each MAX_DELIVERIES and MSG_TERMINATED advisory by durable, and H10's
// open receipts each acknowledgement on an s-<session id> consumer, in the order taken. A payload
// the server reads as no acknowledgement is kept and fails the observation, and so does a live
// record that may lack messages (ErrTapIncomplete): neither is ever read as a short count.
//
// An acknowledgement subject is the reply subject nats-server's consumer gives each delivery
// (ackReply), read as nats.go's parser.GetMetadataFields reads it:
// $JS.ACK.<stream>.<consumer>.<delivered>.<stream seq>.<consumer seq>.<stored>.<pending> (v1),
// or $JS.ACK.<domain>.<account hash>.<stream>.<consumer>.<delivered>.<stream seq>.<consumer seq>.
// <stored>.<pending>, with or without one token more at its end (v2). Its time token is the stored
// message's timestamp, when the stream stored it, and not when the consumer delivered it: every
// delivery of one stored message carries the same one (the spike's captures show the time of
// stored-one.wire's publish on every server's delivery of stream sequence 1).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// ErrUnknownAckPayload is wrapped by the error of an observation holding a message on an
// acknowledgement subject whose payload the server reads as no acknowledgement.
var ErrUnknownAckPayload = errors.New("a message on an acknowledgement subject is no acknowledgement")

// consumerAdvisoryRoot opens every consumer advisory's subject,
// $JS.EVENT.ADVISORY.CONSUMER.<event>.<stream>.<consumer>.
const consumerAdvisoryRoot = "$JS.EVENT.ADVISORY.CONSUMER"

// The events of the consumer advisories the taps read, the subject token after
// consumerAdvisoryRoot (nats-server's JSAdvisoryConsumer*Pre).
const (
	AdvisoryCreated       = "CREATED"
	AdvisoryDeleted       = "DELETED"
	AdvisoryMaxDeliveries = "MAX_DELIVERIES"
	AdvisoryMsgTerminated = "MSG_TERMINATED"
)

// consumerAdvisoryTypes is the JSON type, and the action where it has one, each advisory the taps
// read carries (nats-server's jetstream_events.go): one with another is an error.
var consumerAdvisoryTypes = map[string]struct{ typ, action string }{
	AdvisoryCreated:       {"io.nats.jetstream.advisory.v1.consumer_action", "create"},
	AdvisoryDeleted:       {"io.nats.jetstream.advisory.v1.consumer_action", "delete"},
	AdvisoryMaxDeliveries: {"io.nats.jetstream.advisory.v1.max_deliver", ""},
	AdvisoryMsgTerminated: {"io.nats.jetstream.advisory.v1.terminated", ""},
}

// AckKind is what the server reads an acknowledgement's payload as (nats-server's
// consumer.processAck).
type AckKind string

const (
	// AckPositive is +ACK, and the empty payload and +OK the server reads as it.
	AckPositive AckKind = "+ACK"
	// AckNext is a payload beginning +NXT: an acknowledgement and a pull for more.
	AckNext AckKind = "+NXT"
	// AckNegative is a payload beginning -NAK, bare or with a delay (`-NAK {"delay":…}`).
	AckNegative AckKind = "-NAK"
	// AckInProgress is +WPI, exactly.
	AckInProgress AckKind = "+WPI"
	// AckTerminate is a payload beginning +TERM, bare or with a reason.
	AckTerminate AckKind = "+TERM"
)

// ackKindOf is what the server reads payload as, in processAck's order, "" for a payload it
// ignores.
func ackKindOf(payload []byte) AckKind {
	switch {
	case len(payload) == 0, string(payload) == "+ACK", string(payload) == "+OK":
		return AckPositive
	case bytes.HasPrefix(payload, []byte(AckNext)):
		return AckNext
	case bytes.HasPrefix(payload, []byte(AckNegative)):
		return AckNegative
	case string(payload) == string(AckInProgress):
		return AckInProgress
	case bytes.HasPrefix(payload, []byte(AckTerminate)):
		return AckTerminate
	}
	return ""
}

// AckSubject is what an acknowledgement subject says of the delivery it answers: the v2 form's
// domain ("" for v1, and for the "_" a server with no domain writes) and account hash, the stream
// and the consumer, the delivery count, the stream and consumer sequences, Stored, the stored
// message's timestamp (when the stream stored it, never the delivery's time), and the consumer's
// pending count when it delivered.
type AckSubject struct {
	Domain      string
	AccountHash string
	Stream      string
	Consumer    string
	Delivered   uint64
	StreamSeq   uint64
	ConsumerSeq uint64
	Stored      time.Time
	Pending     uint64
}

// ParseAckSubject reads an acknowledgement subject of the v1 form (7 tokens after $JS.ACK.) or the
// v2 form (9, or 10 with its last token), as nats.go reads one, and refuses any other shape: an
// empty token, or a delivery count, sequence or time that is no decimal number, the counts and
// sequences from 1.
func ParseAckSubject(subject string) (AckSubject, error) {
	rest, ok := strings.CutPrefix(subject, ackSubjectPrefix)
	if !ok {
		return AckSubject{}, fmt.Errorf("%q is no acknowledgement subject: it does not begin with %s", subject, ackSubjectPrefix)
	}
	tokens := strings.Split(rest, ".")
	if slices.Contains(tokens, "") {
		return AckSubject{}, fmt.Errorf("the acknowledgement subject %q has an empty token", subject)
	}
	var a AckSubject
	switch len(tokens) {
	case 7:
	case 9, 10:
		a.Domain, a.AccountHash = tokens[0], tokens[1]
		if a.Domain == "_" {
			a.Domain = ""
		}
		tokens = tokens[2:9]
	default:
		return AckSubject{}, fmt.Errorf("the acknowledgement subject %q has %d tokens after %s, want 7 (v1) or 9 or 10 (v2)", subject, len(tokens), ackSubjectPrefix)
	}
	a.Stream, a.Consumer = tokens[0], tokens[1]
	counts := []*uint64{&a.Delivered, &a.StreamSeq, &a.ConsumerSeq}
	for i, name := range []string{"delivery count", "stream sequence", "consumer sequence"} {
		n, err := strconv.ParseUint(tokens[2+i], 10, 64)
		if err != nil || n == 0 {
			return AckSubject{}, fmt.Errorf("the acknowledgement subject %q: its %s %q is no number from 1", subject, name, tokens[2+i])
		}
		*counts[i] = n
	}
	stored, err := strconv.ParseInt(tokens[5], 10, 64)
	if err != nil || stored < 0 {
		return AckSubject{}, fmt.Errorf("the acknowledgement subject %q: its stored time %q is no count of nanoseconds", subject, tokens[5])
	}
	a.Stored = time.Unix(0, stored).UTC()
	if a.Pending, err = strconv.ParseUint(tokens[6], 10, 64); err != nil {
		return AckSubject{}, fmt.Errorf("the acknowledgement subject %q: its pending count %q is no number", subject, tokens[6])
	}
	return a, nil
}

// AckObservation is one message the tap took on an acknowledgement subject, with its provenance:
// Source is the capture file it was read from, or liveAckSource, Offset its frame's byte offset
// there or its place from 0 in the live tap's record, and Server the server that sent it to the
// tap where known (a capture's INFO server_name, the live tap's connected server). Taken is when
// the live tap took it, on the tap's clock, the zero time for a capture's, which records none.
// Subject and Payload are the message's; AckSubject is what its subject says, and Kind what the
// server reads its payload as, "" for a payload it reads as no acknowledgement.
type AckObservation struct {
	Source  string
	Offset  int64
	Server  string
	Taken   time.Time
	Subject string
	Payload []byte
	Kind    AckKind
	AckSubject
}

// liveAckSource is the Source of a message the live acknowledgement tap took.
const liveAckSource = "acknowledgement tap"

// label names the acknowledgement by its subject and provenance.
func (a AckObservation) label() string {
	return fmt.Sprintf("the acknowledgement on %s at %s offset %d", a.Subject, a.Source, a.Offset)
}

// ConsumerAdvisory is the JSON of a consumer advisory, the fields nats-server's
// jetstream_events.go gives the advisories the taps read: every one's type, id, timestamp (the
// server's clock when it made the advisory), stream and consumer; a create's or delete's action;
// a MAX_DELIVERIES's or MSG_TERMINATED's stream sequence and delivery count, a MSG_TERMINATED's
// consumer sequence and reason; and the domain, where the server has one.
type ConsumerAdvisory struct {
	Type        string    `json:"type"`
	ID          string    `json:"id"`
	Timestamp   time.Time `json:"timestamp"`
	Stream      string    `json:"stream"`
	Consumer    string    `json:"consumer"`
	Action      string    `json:"action"`
	StreamSeq   uint64    `json:"stream_seq"`
	ConsumerSeq uint64    `json:"consumer_seq"`
	Deliveries  uint64    `json:"deliveries"`
	Reason      string    `json:"reason"`
	Domain      string    `json:"domain"`
}

// AdvisoryObservation is one consumer advisory the tap took, with its provenance as an
// AckObservation's, its Event (the subject's token after $JS.EVENT.ADVISORY.CONSUMER.) and its
// JSON.
type AdvisoryObservation struct {
	Source  string
	Offset  int64
	Server  string
	Subject string
	Payload []byte
	Event   string
	ConsumerAdvisory
}

// label names the advisory by its subject and provenance.
func (a AdvisoryObservation) label() string {
	return fmt.Sprintf("the advisory on %s at %s offset %d", a.Subject, a.Source, a.Offset)
}

// readAck is the observation of the message on subject with payload, read from source at offset.
func readAck(source string, offset int64, server, subject string, payload []byte) (AckObservation, error) {
	ack, err := ParseAckSubject(subject)
	if err != nil {
		return AckObservation{}, fmt.Errorf("envoyload: %s offset %d: %w", source, offset, err)
	}
	return AckObservation{Source: source, Offset: offset, Server: server, Subject: subject, Payload: payload, Kind: ackKindOf(payload), AckSubject: ack}, nil
}

// readAdvisory is the observation of the advisory on subject with payload, read from source at
// offset. Its subject has an event, a stream and a consumer, and its JSON a type, an id, a
// timestamp and the subject's stream and consumer; a create, delete, MAX_DELIVERIES or
// MSG_TERMINATED has the type, and the action, consumerAdvisoryTypes gives it.
func readAdvisory(source string, offset int64, server, subject string, payload []byte) (AdvisoryObservation, error) {
	fail := func(format string, args ...any) (AdvisoryObservation, error) {
		return AdvisoryObservation{}, fmt.Errorf("envoyload: the advisory on %s at %s offset %d: %s", subject, source, offset, fmt.Sprintf(format, args...))
	}
	rest, ok := strings.CutPrefix(subject, consumerAdvisoryRoot+".")
	tokens := strings.Split(rest, ".")
	if !ok || len(tokens) != 3 || slices.Contains(tokens, "") {
		return fail("its subject is not %s.<event>.<stream>.<consumer>", consumerAdvisoryRoot)
	}
	a := AdvisoryObservation{Source: source, Offset: offset, Server: server, Subject: subject, Payload: payload, Event: tokens[0]}
	if err := json.Unmarshal(payload, &a.ConsumerAdvisory); err != nil {
		return fail("its JSON does not read: %v", err)
	}
	switch {
	case a.Type == "" || a.ID == "" || a.Timestamp.IsZero():
		return fail("its JSON has no type, id or timestamp")
	case a.Stream != tokens[1] || a.Consumer != tokens[2]:
		return fail("its JSON names consumer %q of stream %q, not its subject's", a.Consumer, a.Stream)
	}
	if want, ok := consumerAdvisoryTypes[a.Event]; ok && (a.Type != want.typ || a.Action != want.action) {
		return fail("a %s advisory has type %q and action %q, want %q and %q", a.Event, a.Type, a.Action, want.typ, want.action)
	}
	return a, nil
}

// AckFromFrame is the observation of a captured MSG or HMSG frame on an acknowledgement subject
// read from source, its payload the bytes after any header block, as the server reads it. Server
// is left empty: ReadAckCapture gives it from the capture's INFO.
func AckFromFrame(source string, f WireFrame) (AckObservation, error) {
	if f.Op != WireMsg && f.Op != WireHMsg {
		return AckObservation{}, fmt.Errorf("envoyload: %s: the %s at wire offset %d is no message", source, f.Op, f.Offset)
	}
	return readAck(source, f.Offset, "", f.Subject, f.Payload)
}

// AdvisoryFromFrame is the observation of a captured MSG frame holding a consumer advisory read
// from source. Server is left empty, as AckFromFrame leaves it.
func AdvisoryFromFrame(source string, f WireFrame) (AdvisoryObservation, error) {
	if f.Op != WireMsg && f.Op != WireHMsg {
		return AdvisoryObservation{}, fmt.Errorf("envoyload: %s: the %s at wire offset %d is no message", source, f.Op, f.Offset)
	}
	return readAdvisory(source, f.Offset, "", f.Subject, f.Payload)
}

// ReadAckCapture reads a capture of an observer on acknowledgement subjects or consumer
// advisories (the spike's ack-copies.wire, consumer-advisories.wire): each message, in the
// capture's order, with Server the server_name of the capture's INFO. A message on any other
// subject, a capture whose INFO frames name two servers and a frame that does not read are each
// an error; any failure returns nothing.
func ReadAckCapture(source string, data []byte) ([]AckObservation, []AdvisoryObservation, error) {
	frames, err := ReadWire(bytes.NewReader(data))
	if err != nil {
		return nil, nil, fmt.Errorf("envoyload: %s: %w", source, err)
	}
	var (
		server     string
		acks       []AckObservation
		advisories []AdvisoryObservation
		problems   []error
	)
	for _, f := range frames {
		switch f.Op {
		case WireInfo:
			info, err := f.ServerInfo()
			switch {
			case err != nil:
				problems = append(problems, err)
			case server != "" && info.ServerName != server:
				problems = append(problems, fmt.Errorf("the INFO at wire offset %d names server %q after %q", f.Offset, info.ServerName, server))
			default:
				server = info.ServerName
			}
		case WireMsg, WireHMsg:
			switch {
			case strings.HasPrefix(f.Subject, ackSubjectPrefix):
				ack, err := AckFromFrame(source, f)
				if err != nil {
					problems = append(problems, err)
					continue
				}
				ack.Server = server
				acks = append(acks, ack)
			case strings.HasPrefix(f.Subject, consumerAdvisoryRoot+"."):
				advisory, err := AdvisoryFromFrame(source, f)
				if err != nil {
					problems = append(problems, err)
					continue
				}
				advisory.Server = server
				advisories = append(advisories, advisory)
			default:
				problems = append(problems, fmt.Errorf("the message on %s at wire offset %d is neither an acknowledgement nor a consumer advisory", f.Subject, f.Offset))
			}
		}
	}
	if len(problems) > 0 {
		return nil, nil, fmt.Errorf("envoyload: %s: %w", source, errors.Join(problems...))
	}
	return acks, advisories, nil
}

// DurableAckKey is one count of H9's acknowledgements: one kind sent on one consumer of a
// stream that is no session's.
type DurableAckKey struct {
	Stream   string
	Consumer string
	Kind     AckKind
}

// TerminalEndKey is one count of H9's terminal ends: one consumer's advisories of one event,
// MAX_DELIVERIES or MSG_TERMINATED.
type TerminalEndKey struct {
	Stream   string
	Consumer string
	Event    string
}

// SessionAck is one acknowledgement on a session's consumer, s-<SessionID>, for H10's open
// receipts: its stream, sequences and delivery count are its subject's.
type SessionAck struct {
	SessionID string
	AckObservation
}

// AckTapObservation is one reading of the acknowledgement tap: every acknowledgement and
// advisory taken, in the order taken; DurableAcks, each acknowledgement of a consumer that is no
// session's counted by stream, consumer and kind; TerminalEnds, each MAX_DELIVERIES and
// MSG_TERMINATED advisory counted by stream, consumer and event; and SessionAcks, each
// acknowledgement on a session's consumer, in the order taken.
type AckTapObservation struct {
	Acks         []AckObservation
	Advisories   []AdvisoryObservation
	DurableAcks  map[DurableAckKey]int
	TerminalEnds map[TerminalEndKey]int
	SessionAcks  []SessionAck
}

// sessionOfConsumer is the session id of a session's consumer, s-<session id>
// (bus.SessionConsumerName), and whether consumer is one.
func sessionOfConsumer(consumer string) (string, bool) {
	id, ok := strings.CutPrefix(consumer, sessionConsumerNamePrefix)
	return id, ok && id != ""
}

// ObserveAcks reads acks and advisories, in the order taken, into an observation. An
// acknowledgement whose payload the server reads as no acknowledgement fails it, naming each such
// message and wrapping ErrUnknownAckPayload, and returns no observation.
func ObserveAcks(acks []AckObservation, advisories []AdvisoryObservation) (AckTapObservation, error) {
	obs := AckTapObservation{Acks: acks, Advisories: advisories, DurableAcks: map[DurableAckKey]int{}, TerminalEnds: map[TerminalEndKey]int{}}
	var problems []error
	for _, a := range acks {
		if a.Kind == "" {
			problems = append(problems, fmt.Errorf("%s: the server reads its payload %q as no acknowledgement: %w", a.label(), a.Payload, ErrUnknownAckPayload))
			continue
		}
		if session, ok := sessionOfConsumer(a.Consumer); ok {
			obs.SessionAcks = append(obs.SessionAcks, SessionAck{SessionID: session, AckObservation: a})
			continue
		}
		obs.DurableAcks[DurableAckKey{Stream: a.Stream, Consumer: a.Consumer, Kind: a.Kind}]++
	}
	for _, a := range advisories {
		if a.Event == AdvisoryMaxDeliveries || a.Event == AdvisoryMsgTerminated {
			obs.TerminalEnds[TerminalEndKey{Stream: a.Stream, Consumer: a.Consumer, Event: a.Event}]++
		}
	}
	if len(problems) > 0 {
		return AckTapObservation{}, fmt.Errorf("envoyload: the acknowledgement tap: %w", errors.Join(problems...))
	}
	return obs, nil
}

// AckTap is the live acknowledgement tap: a subscription on a harness connection to the
// acknowledgements of ENVOY_NOTIFICATIONS and one to the consumer advisories, keeping each
// message in the order taken. Flush and Close are its liveTap's; its methods can run
// concurrently.
type AckTap struct {
	*liveTap
	server string
	record []tapMessage
}

// tapMessage is one message the acknowledgement tap took, an advisory or an acknowledgement, and
// when it took it.
type tapMessage struct {
	advisory bool
	subject  string
	payload  []byte
	taken    time.Time
}

// StartAckTap subscribes conn, a harness connection allowed to subscribe to
// $JS.ACK.ENVOY_NOTIFICATIONS.> and $JS.EVENT.ADVISORY.CONSUMER.> and to publish its markers
// there, before it returns; start it with the request tap, before any measured process starts.
// Each subscription has no pending limit, and a record that may still lack messages (a drop, or a
// reconnect or close of conn during the tap's life) fails Observe. Flush publishes a marker
// under each subscription that no stream or consumer answers: a consumer token no consumer is
// named, and an advisory event no server sends. The caller owns conn and closes it after Close.
func StartAckTap(conn *nats.Conn) (*AckTap, error) {
	t := &AckTap{server: conn.ConnectedServerName()}
	core, err := startLiveTap(liveAckSource, conn, "_ATAP", []string{ackSubjectPrefix + bus.Stream, consumerAdvisoryRoot}, func(root string, msg *nats.Msg, marker bool) {
		if !marker {
			t.record = append(t.record, tapMessage{advisory: root == consumerAdvisoryRoot, subject: msg.Subject, payload: msg.Data, taken: time.Now()})
		}
	})
	if err != nil {
		return nil, err
	}
	t.liveTap = core
	return t, nil
}

// Observe reads the record, through the readers the captures take, into an observation; its
// offsets are each message's place in the record from 0, and its Server the server conn was
// connected to at the start. A record that may lack messages fails it, wrapping
// ErrTapIncomplete, as ObserveAcks's failures do; any failure returns no observation.
func (t *AckTap) Observe() (AckTapObservation, error) {
	var taken []tapMessage
	var problems []error
	if err := t.taken(func() { taken = slices.Clone(t.record) }); err != nil {
		problems = append(problems, err)
	}
	var acks []AckObservation
	var advisories []AdvisoryObservation
	for i, m := range taken {
		if m.advisory {
			advisory, err := readAdvisory(liveAckSource, int64(i), t.server, m.subject, m.payload)
			if err != nil {
				problems = append(problems, err)
				continue
			}
			advisories = append(advisories, advisory)
			continue
		}
		ack, err := readAck(liveAckSource, int64(i), t.server, m.subject, m.payload)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		ack.Taken = m.taken
		acks = append(acks, ack)
	}
	obs, err := ObserveAcks(acks, advisories)
	if err != nil {
		problems = append(problems, err)
	}
	if len(problems) > 0 {
		return AckTapObservation{}, errors.Join(problems...)
	}
	return obs, nil
}
