// Package publish stores the Legion daemon's own messages in Envoy's notification stream,
// ENVOY_NOTIFICATIONS, over the daemon's own NATS connection and under the daemon's own grant in
// the account that holds the stream: its state lane (contracts.LegionStateSubject) and its
// agent-input family (native.AgentInputSubject). It is the operation the daemon calls in place of
// the listener's publish route for those messages. Like natsdial, it is a public package, so the
// daemon's module, which Go's internal rule keeps out of this module's internal packages, can call
// it. A native session's own sends go through the same publish and the same answers
// (SessionSender), which package nativeclient makes on each connection of a session.
//
// # One publication, one id
//
// Each publish carries its PublicationID as its Nats-Msg-Id: the outbox row's dedupe key, the
// destination subject and a nonce of 128 random bits that the daemon stores in the row before the
// row's first publish. NATS drops a duplicate by Nats-Msg-Id across the whole stream, whatever the
// subject (nats-server's checkMsgId), so an id a session can predict, such as the dedupe key and
// the subject alone, could be taken by a session's own publish first, and the daemon's message would
// then be answered as a duplicate and never stored. No session can learn the nonce before the
// first publish stores it, so a duplicate answer under the id can only be the row's own earlier
// publish, and Stored counts it as stored with no read of the stream.
//
// # Answers
//
// Stored answers ResultStored with the stream's sequence, or ResultDuplicate with the sequence the
// stream names for the copy it already holds. Every failure is a *Refused, which asking again
// cannot clear, or an *Outage, which it can, each with a Reason:
//
//   - a subject neither builder made, a malformed id, an id for another subject, and an envelope
//     that does not validate or names another topic are refused before anything is published;
//   - a message past the server's max payload (nats.go's own check, nats.ErrMaxPayload) or past the
//     stream's message or header size (JetStream 10054, 10097) is refused, ReasonTooLarge;
//   - a subject outside the connection's grant is refused, ReasonOutsideGrant: the server says so
//     only in its asynchronous permission error. Subject-local ordering and a PONG frontier keep
//     that error attached to its own call even when the error callback runs after that call ended;
//   - a "no responders" answer is refused, ReasonUncaptured, only when a read of the stream's
//     configuration (STREAM.INFO) confirms the stream does not capture the subject; a read that
//     finds the subject captured is ReasonNoLeader, since no copy of the stream took the publish,
//     and a read that fails is ReasonUnconfirmed, a read the connection's grant does not hold among
//     them, as the daemon's grant holds no STREAM.INFO of the stream: the server's refusal of that
//     read ends it at once, as it ends a publish outside the grant;
//   - another stream answering for the subject (JetStream 10060, an expected stream that does not
//     match) is refused, ReasonUncaptured, since no two streams of an account capture one subject;
//   - a full stream under its discard-new rule (JetStream 10077 naming a limit) is ReasonStreamFull,
//     a publish under an id the stream still has in process (JetStream 10158) ReasonInProcess, and
//     any other answer of the stream ReasonStreamError;
//   - a connection that is closed, draining or disconnected before the publish goes out is
//     ReasonUnavailable; a connection lost once it has gone out, while it waits for its
//     acknowledgement, an acknowledgement that did not arrive within the acknowledgement wait, and
//     any other failure of the send are ReasonNoAcknowledgement, since the stream may hold it.
//
// A retry of an *Outage keeps the publication id and the body, so the stream's duplicate window
// keeps one copy. Stored takes no charge of the sender budget: the daemon's own messages are
// uncounted. A SessionSender takes none either: package nativeclient charges a session's counted
// send through the catch-up service before it sends, and no answer gives that charge back.
package publish

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// DefaultAcknowledgementWait is the acknowledgement wait of a Publisher whose Options name none:
// the module's bound on one stored publish, internal/bus's publishBound, the bound of the stored
// publish the listener's publish route makes for the daemon.
const DefaultAcknowledgementWait = 5 * time.Second

// Clock is the part of the module's clock package Stored waits on, with that interface's
// signature, so its Real and a test's clocktest.Fake both fit: WithTimeout arms each publish's
// acknowledgement wait.
type Clock interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// Options are what a Publisher publishes with. Each zero value is the default.
type Options struct {
	// AcknowledgementWait bounds the subject's turn, its permission-error fence, the stream's
	// acknowledgement and any confirming read of its configuration. 0 is DefaultAcknowledgementWait.
	AcknowledgementWait time.Duration
	// Clock arms the acknowledgement wait. nil is the wall clock (clock.Real).
	Clock Clock
}

// Publisher stores the daemon's messages over one NATS connection (Stored). It is safe for
// concurrent use.
type Publisher struct {
	js    jetstream.JetStream
	wait  time.Duration
	clock Clock
	calls *coordinator
}

type refusalWait struct {
	mu        sync.Mutex
	cancel    context.CancelFunc
	ctx       context.Context
	ended     bool
	violation error
}

// New uses nc without taking ownership of the connection. The first New or NewSessionSender
// owns nc's error handler until nc closes; install external error handlers before that call.
// Each error reaches the original external handler once. New sets no closed handler: nc's stays
// its owner's.
//
// While a subject has an active managed call, route every publish to that subject through this
// package, including stream-configuration reads. Publishers on the same connection share subject
// ordering, not clocks or acknowledgement waits. The first call on a subject and a call after an
// uncertain result fence earlier permission errors with PING/PONG within the calling Publisher's
// bound. A failed fence publishes no successor and the next call must fence again.
func New(nc *nats.Conn, opts Options) (*Publisher, error) {
	if nc == nil {
		return nil, errors.New("publish: no NATS connection")
	}
	if opts.AcknowledgementWait < 0 {
		return nil, fmt.Errorf("publish: the acknowledgement wait is %s; it must not be negative", opts.AcknowledgementWait)
	}
	p := &Publisher{
		wait:  cmp.Or(opts.AcknowledgementWait, DefaultAcknowledgementWait),
		clock: cmp.Or[Clock](opts.Clock, clock.Real()),
	}
	js, err := jetstream.New(nc)
	if err != nil {
		return nil, fmt.Errorf("publish: %w", err)
	}
	p.js = js
	p.calls = coordinate(nc)
	return p, nil
}

// Result is what the stream did with a publication Stored sent.
type Result string

const (
	// ResultStored is a publication the stream stored under this publish.
	ResultStored Result = "stored"
	// ResultDuplicate is a publication the stream already held under its id: the row's own earlier
	// publish, or a session send's own, since no other session can learn the id before that
	// publish stores it.
	ResultDuplicate Result = "duplicate"
)

// Stored is the stream's acknowledgement of a publication: its Result and the stream sequence of
// the copy the stream holds, the one this publish stored or, for a duplicate, the earlier one.
type Stored struct {
	Result   Result
	Sequence uint64
}

// Reason names why a publish failed, in a *Refused or an *Outage.
type Reason string

// The reasons of a *Refused: the same publish is refused again however often it is sent.
const (
	// ReasonSubject is a subject neither contracts.LegionStateSubject nor native.AgentInputSubject
	// built; and, of a session's own send, one that holds white space, which nats.go publishes to
	// no server.
	ReasonSubject Reason = "subject"
	// ReasonPublicationID is an id NewPublicationID did not make for the subject: one with another
	// destination, a malformed nonce or no dedupe key; and a session send's empty message id
	// (SessionSender.Send).
	ReasonPublicationID Reason = "publication_id"
	// ReasonEnvelope is an envelope that does not validate, or whose topic is not the subject.
	ReasonEnvelope Reason = "envelope"
	// ReasonTooLarge is a message past the server's max payload or the stream's message or header
	// size.
	ReasonTooLarge Reason = "too_large"
	// ReasonOutsideGrant is a subject the connection's grant may not publish to.
	ReasonOutsideGrant Reason = "outside_grant"
	// ReasonUncaptured is a subject the stream does not capture, as a read of its configuration
	// confirmed, or as another stream's answer for it showed.
	ReasonUncaptured Reason = "uncaptured"
)

// The reasons of an *Outage: the same publish may be stored once the outage ends.
const (
	// ReasonUnavailable is a connection that is closed, draining or not connected before the
	// publish goes out: the stream holds nothing of it.
	ReasonUnavailable Reason = "unavailable"
	// ReasonStreamFull is a stream that holds one of its limits and discards new messages.
	ReasonStreamFull Reason = "stream_full"
	// ReasonNoLeader is a "no responders" answer for a subject the stream's configuration captures:
	// no copy of the stream took the publish.
	ReasonNoLeader Reason = "no_leader"
	// ReasonUnconfirmed is a "no responders" answer whose read of the stream's configuration failed,
	// a stream that is not there and a grant that does not hold the read among the reasons.
	ReasonUnconfirmed Reason = "unconfirmed"
	// ReasonInProcess is a publish under an id the stream still has in process from an earlier
	// publish, which answers as a duplicate once that publish is stored.
	ReasonInProcess Reason = "in_process"
	// ReasonStreamError is any other answer of the stream's that stored nothing.
	ReasonStreamError Reason = "stream_error"
	// ReasonNoAcknowledgement is a publish whose acknowledgement did not arrive within the wait,
	// whose connection was lost while it waited, or whose send failed for a reason no other names.
	// The stream may hold it.
	ReasonNoAcknowledgement Reason = "no_acknowledgement"
)

// Refused is a publish that asking again cannot clear: its Reason, the subject, and the failure
// beneath it.
type Refused struct {
	Reason  Reason
	Subject string
	Err     error
}

func (e *Refused) Error() string {
	return fmt.Sprintf("publish: %s refused (%s): %v", e.Subject, e.Reason, e.Err)
}

func (e *Refused) Unwrap() error { return e.Err }

// Outage is a publish that asking again can clear: its Reason, the subject, and the failure
// beneath it.
type Outage struct {
	Reason  Reason
	Subject string
	Err     error
}

func (e *Outage) Error() string {
	return fmt.Sprintf("publish: %s not stored (%s): %v", e.Subject, e.Reason, e.Err)
}

func (e *Outage) Unwrap() error { return e.Err }

// The JetStream error codes Stored reads that nats.go names no constant for (nats-server's
// jetstream_errors_generated.go): JSStreamHeaderExceedsMaximumErr, JSStreamNotMatchErr,
// JSStreamStoreFailedF and JSStreamDuplicateMessageConflict.
const (
	codeHeaderExceedsMaximum jetstream.ErrorCode = 10097
	codeStreamNotMatch       jetstream.ErrorCode = 10060
	codeStoreFailed          jetstream.ErrorCode = 10077
	codeDuplicateInProcess   jetstream.ErrorCode = 10158
)

// limitsReached are the descriptions nats-server gives codeStoreFailed when a stream under its
// discard-new rule holds one of its limits (ErrMaxMsgs, ErrMaxBytes and ErrMaxMsgsPerSubject in its
// store.go): a full stream, which takes the same publish once age has made room.
var limitsReached = []string{
	"maximum messages exceeded",
	"maximum bytes exceeded",
	"maximum messages per subject exceeded",
}

// Stored publishes env to subject, under id as its Nats-Msg-Id and Nats-Expected-Stream set to
// ENVOY_NOTIFICATIONS (bus.Stream), and answers the stream's acknowledgement (the package's doc
// names every answer). subject must be one contracts.LegionStateSubject or native.AgentInputSubject
// built, id one NewPublicationID made for it, and env an envelope that validates with subject as
// its topic; anything else is a *Refused before anything is published. The publish waits for its
// acknowledgement within ctx and the Publisher's acknowledgement wait, armed on its clock.
func (p *Publisher) Stored(ctx context.Context, subject string, id PublicationID, env listenerwire.Envelope) (Stored, error) {
	if err := checkSubject(subject); err != nil {
		return Stored{}, &Refused{Reason: ReasonSubject, Subject: subject, Err: err}
	}
	if _, _, err := id.Split(subject); err != nil {
		return Stored{}, &Refused{Reason: ReasonPublicationID, Subject: subject, Err: err}
	}
	body, err := EnvelopeBody(subject, env)
	if err != nil {
		return Stored{}, &Refused{Reason: ReasonEnvelope, Subject: subject, Err: err}
	}
	return p.publish(ctx, subject, string(id), body)
}

// SessionSender stores a native session's own sends in ENVOY_NOTIFICATIONS over the session's
// own connection, which package nativeclient dials, with Stored's answers and acknowledgement
// wait (Send): a session's send and the daemon's publish name each acknowledgement the same way.
// It is safe for concurrent use.
type SessionSender struct {
	p *Publisher
}

// NewSessionSender uses New's shared subject ordering and owns nc's error handler on the same
// terms: install external error handlers before construction, and route all publishes to a
// managed subject through this package while its call is active.
func NewSessionSender(nc *nats.Conn, opts Options) (*SessionSender, error) {
	p, err := New(nc, opts)
	if err != nil {
		return nil, err
	}
	return &SessionSender{p: p}, nil
}

// Send publishes body to subject under msgID as its Nats-Msg-Id and Nats-Expected-Stream set to
// ENVOY_NOTIFICATIONS, and answers the stream's acknowledgement as Stored does once its checks
// pass (the package's doc names every answer). It checks no subject and no id beyond refusing an
// empty one: the session's grant decides what it may publish, and the library draws each send's id
// from 128 random bits, so a duplicate answer under it is the send's own earlier publish.
func (s *SessionSender) Send(ctx context.Context, subject, msgID string, body []byte) (Stored, error) {
	if msgID == "" {
		return Stored{}, &Refused{Reason: ReasonPublicationID, Subject: subject, Err: errors.New("the message id is empty")}
	}
	return s.p.publish(ctx, subject, msgID, body)
}

// publish publishes body to subject under msgID and answers the stream's acknowledgement, within
// ctx and the Publisher's acknowledgement wait, armed on its clock.
func (p *Publisher) publish(ctx context.Context, subject, msgID string, body []byte) (Stored, error) {
	// nats.go bounds a JetStream call whose context reports no deadline by a wait of its own on the
	// wall clock, and a fake clock's context reports none, so the wait is shown one
	// (clock.WithShownTimeout) and still ends only where the Publisher's clock ends it.
	waited, release := clock.WithShownTimeout(p.clock, ctx, p.wait)
	defer release()
	sent, cancel := context.WithCancel(waited)
	defer cancel()
	wait, err := p.calls.begin(sent, subject, cancel)
	if err != nil {
		return Stored{}, p.failure(waited, subject, err)
	}
	open := !p.calls.conn.IsClosed()
	// nats.go would send again after a "no responders" answer, waiting between the sends on the wall
	// clock (time.After); none is made, so every wait runs on the Publisher's clock, and the read of
	// the stream's configuration decides what the answer means (noResponders).
	ack, err := p.js.PublishMsg(sent, bus.NotificationMessage(subject, msgID, body), jetstream.WithRetryAttempts(0))
	violation := p.calls.end(subject, wait, err)
	switch {
	case err == nil && ack.Duplicate:
		return Stored{Result: ResultDuplicate, Sequence: ack.Sequence}, nil
	case err == nil:
		return Stored{Result: ResultStored, Sequence: ack.Sequence}, nil
	case violation != nil:
		return Stored{}, &Refused{Reason: ReasonOutsideGrant, Subject: subject, Err: violation}
	case open && (errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrDisconnected)):
		return Stored{}, &Outage{Reason: ReasonNoAcknowledgement, Subject: subject, Err: err}
	}
	return Stored{}, p.failure(waited, subject, err)
}

// EnvelopeBody is env as a stored publish to subject carries it, its JSON, once it validates and
// names subject as its topic: a reader of the stream takes a message's topic from the envelope it
// holds. Stored refuses a body it cannot make, ReasonEnvelope.
func EnvelopeBody(subject string, env listenerwire.Envelope) ([]byte, error) {
	if err := env.ValidateSend(); err != nil {
		return nil, fmt.Errorf("the envelope does not validate: %w", err)
	}
	if env.Topic != subject {
		return nil, fmt.Errorf("the envelope's topic %q is not the subject", env.Topic)
	}
	return json.Marshal(env)
}

// failure names err, a publish's failure that is not the server's refusal under the grant, as the
// *Refused or *Outage it is (the package's doc). ctx is the publish's acknowledgement wait, which
// bounds the read of the stream's configuration after a "no responders" answer too.
func (p *Publisher) failure(ctx context.Context, subject string, err error) error {
	var answered *jetstream.APIError
	switch {
	case errors.Is(err, nats.ErrMaxPayload):
		return &Refused{Reason: ReasonTooLarge, Subject: subject, Err: err}
	case errors.Is(err, jetstream.ErrNoStreamResponse):
		return p.noResponders(ctx, subject, err)
	case errors.As(err, &answered):
		return streamAnswer(subject, answered.ErrorCode, answered.Description, err)
	case errors.Is(err, nats.ErrConnectionClosed), errors.Is(err, nats.ErrConnectionDraining),
		errors.Is(err, nats.ErrDisconnected), errors.Is(err, nats.ErrReconnectBufExceeded), errors.Is(err, nats.ErrNoServers):
		return &Outage{Reason: ReasonUnavailable, Subject: subject, Err: err}
	}
	return &Outage{Reason: ReasonNoAcknowledgement, Subject: subject, Err: err}
}

// streamAnswer names the stream's error answer to a publish, code and description, as the
// *Refused or *Outage it is. err is the publish's error, which carries the answer.
func streamAnswer(subject string, code jetstream.ErrorCode, description string, err error) error {
	switch code {
	case jetstream.JSErrCodeStreamMessageExceedsMaximum, codeHeaderExceedsMaximum:
		return &Refused{Reason: ReasonTooLarge, Subject: subject, Err: err}
	case codeStreamNotMatch:
		return &Refused{Reason: ReasonUncaptured, Subject: subject, Err: err}
	case codeStoreFailed:
		if slices.Contains(limitsReached, description) {
			return &Outage{Reason: ReasonStreamFull, Subject: subject, Err: err}
		}
	case codeDuplicateInProcess:
		return &Outage{Reason: ReasonInProcess, Subject: subject, Err: err}
	}
	return &Outage{Reason: ReasonStreamError, Subject: subject, Err: err}
}

// streamInfoSubject is the JetStream API subject of the read of the stream's configuration, which
// the server refuses under a grant that does not hold it, as the daemon's does not.
const streamInfoSubject = "$JS.API.STREAM.INFO." + bus.Stream

// noResponders names a publish nothing answered, answer, by a read of the stream's configuration
// within ctx: a stream that does not capture the subject is a *Refused, one that captures it an
// *Outage with no copy that took the publish, and a read that fails an *Outage the read could not
// confirm. A "no responders" answer alone cannot tell a subject no stream captures from a stream
// whose group is between leaders, which takes the same publish once it has elected one.
func (p *Publisher) noResponders(ctx context.Context, subject string, answer error) error {
	read, cancel := context.WithCancel(ctx)
	defer cancel()
	wait, err := p.calls.begin(read, streamInfoSubject, cancel)
	var stream jetstream.Stream
	if err == nil {
		stream, err = p.js.Stream(read, bus.Stream)
		if violation := p.calls.end(streamInfoSubject, wait, err); violation != nil {
			err = violation
		}
	}
	if err != nil {
		return &Outage{Reason: ReasonUnconfirmed, Subject: subject,
			Err: fmt.Errorf("%w, and the read of stream %s's configuration failed: %w", answer, bus.Stream, err)}
	}
	subjects := stream.CachedInfo().Config.Subjects
	if !slices.ContainsFunc(subjects, func(pattern string) bool { return bus.SubjectContains(pattern, subject) }) {
		return &Refused{Reason: ReasonUncaptured, Subject: subject,
			Err: fmt.Errorf("%w: stream %s captures %s, and not the subject", answer, bus.Stream, strings.Join(subjects, ", "))}
	}
	return &Outage{Reason: ReasonNoLeader, Subject: subject,
		Err: fmt.Errorf("%w: stream %s captures the subject, and no copy of it took the publish", answer, bus.Stream)}
}

// checkSubject refuses a subject neither of the two builders of the daemon's messages made: the
// state lane, contracts.LegionStateSubject of a Legion project token (lowercase letters and digits,
// a token listenerwire.LegionProjectToken leaves as it is), and the agent-input family,
// native.AgentInputSubject, which ParseAgentInputSubject reads as one of the family.
func checkSubject(subject string) error {
	tokens := strings.Split(subject, ".")
	if len(tokens) == 4 {
		token := tokens[2]
		if projectToken, err := listenerwire.LegionProjectToken(token); err == nil && projectToken == token && contracts.LegionStateSubject(token) == subject {
			return nil
		}
	}
	if native.ParseAgentInputSubject(subject).Class == native.AgentInputInFamily {
		return nil
	}
	return fmt.Errorf("%q is neither a Legion project's state lane nor a subject of its agent-input family", subject)
}
