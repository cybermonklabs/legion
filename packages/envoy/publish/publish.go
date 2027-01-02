// Package publish stores the Legion daemon's own messages in Envoy's notification stream,
// ENVOY_NOTIFICATIONS, over the daemon's own NATS connection and under the daemon's own grant: its
// state lane (contracts.LegionStateSubject), its worker lane (contracts.LegionWorkerSubject) and its
// agent-input family (native.AgentInputSubject). It is public, so the daemon's module, which Go's
// internal rule keeps out of this module's internal packages, can call it.
//
// # One publication, one id
//
// Each publish carries its PublicationID as its Nats-Msg-Id: the outbox row's dedupe key, the
// destination subject and a nonce of 128 random bits that the daemon stores in the row before the
// row's first publish. NATS drops a duplicate by Nats-Msg-Id across the whole stream, whatever the
// subject (nats-server's checkMsgId), so an id a session can predict, such as the dedupe key and
// the subject alone, could be taken by a session's own publish first, and the daemon's message would
// then be answered as a duplicate and never stored. No session can learn the nonce before the
// first publish, so Stored counts a duplicate answer under the id as the row's own earlier publish,
// with no read of the stream.
//
// One login is the limit of that. A core subscriber of the subject receives a publish with its id
// also where the stream stores nothing of it, and the hosts' shared login (natsgrant.Host)
// subscribes to both lanes. A program with that login could store a message under the id before the
// daemon's retry. It may publish to both lanes as it is.
//
// # Answers
//
// Stored answers ResultStored with the stream's sequence, or ResultDuplicate with the sequence the
// stream names for the copy it already holds. Every failure is a *Refused, which asking again
// cannot clear, or an *Outage, which it can, each with a Reason:
//
//   - a subject that none of those builders made or one past native.SubjectMaxBytes, a malformed id, an id for
//     another subject, and an envelope that its readers refuse (listenerwire.DecodeEnvelope) or that
//     names another topic are refused before anything is published;
//   - a message past the server's max payload (nats.go's own check, nats.ErrMaxPayload) or past the
//     stream's message or header size (JetStream 10054, 10097, and 10077 for "message too large") is
//     refused, ReasonTooLarge;
//   - a subject outside the connection's grant is refused, ReasonOutsideGrant: the server says so
//     only in its asynchronous permission error, which New ties to its own call;
//   - a "no responders" answer is refused, ReasonUncaptured, only when a read of the stream's
//     configuration (STREAM.INFO) confirms the stream does not capture the subject; a read that
//     finds the subject captured is ReasonNoLeader, since no copy of the stream took the publish,
//     and a read that fails, or is still open when the call's wait ends, is ReasonUnconfirmed. So is
//     a read the connection's grant does not hold: the server's refusal of that read ends it at
//     once, as it ends a publish outside the grant;
//   - another stream answering for the subject (JetStream 10060, an expected stream that does not
//     match) is refused, ReasonUncaptured, since no two streams of an account capture one subject;
//   - a full stream under its discard-new rule (JetStream 10077 naming a limit) is ReasonStreamFull,
//     a publish under an id the stream still has in process (JetStream 10158) ReasonInProcess, and
//     any other answer of the stream ReasonStreamError;
//   - a connection that is closed, draining or lost before the publish goes out, or whose buffer for
//     a reconnect is full, is ReasonUnavailable. A call made while the connection reconnects waits
//     at its flush, and publishes once the connection is back within its wait. A publish that nats.go
//     took as the connection dropped stays in that buffer, and can go out after the call has ended;
//   - a connection lost while the publish waits for its acknowledgement, an acknowledgement that did
//     not arrive within the wait, an answer that is not the stream's or names no sequence, and any
//     other failure of the send are ReasonNoAcknowledgement, since the stream may hold the message.
//
// A retry of an *Outage keeps the publication id and the body, so the stream's duplicate window
// keeps one copy. Stored takes no charge of a sender budget: the daemon's own messages are
// uncounted.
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

// DefaultAcknowledgementWait is the acknowledgement wait of a Publisher whose Options name none,
// the bound of the publish that the listener's publish route makes for the daemon.
const DefaultAcknowledgementWait = bus.PublishBound

// Options are what a Publisher publishes with. Each zero value is the default.
type Options struct {
	// AcknowledgementWait bounds each call of Stored as a whole: the wait for the subject's turn,
	// the flush before the publish, the stream's acknowledgement and any confirming read of its
	// configuration. 0 is DefaultAcknowledgementWait.
	AcknowledgementWait time.Duration
	// Clock arms the acknowledgement wait. nil is the wall clock (clock.Real).
	Clock clock.Timeouts
}

// Publisher stores the daemon's messages over one NATS connection (Stored). It is safe for
// concurrent use.
type Publisher struct {
	js    jetstream.JetStream
	wait  time.Duration
	clock clock.Timeouts
	calls *coordinator
}

type refusalWait struct {
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	ended     bool
	violation error
	unserved  error
}

func (w *refusalWait) noResponders(answer error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unserved = answer
}

func (w *refusalWait) atTheEnd(subject string, ended error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.violation != nil:
		return &Refused{Reason: ReasonOutsideGrant, Subject: subject, Err: w.violation}
	case w.unserved != nil:
		return unconfirmed(subject, w.unserved, ended)
	}
	return &Outage{Reason: ReasonNoAcknowledgement, Subject: subject, Err: ended}
}

// New makes a Publisher on nc, which stays its owner's. The first New on nc takes nc's error handler
// until nc closes, since the server reports a subject outside the grant only there: install any
// other handler before that call, and it still hears each error once. New leaves nc's closed handler
// alone.
//
// Publishers on one connection share each subject's turns, and keep their own clocks and waits. One
// call at a time publishes on a subject, so route every publish to a subject through this package
// while a call on it is open. Each call flushes the connection before it publishes, unless it takes
// its turn from an open call whose answer was certain, and publishes nothing when that flush fails.
// nats.go picks the error handler when it reads an error, not when it calls it, so the flush leaves
// each permission error with the call that caused it, however late nats.go calls the handler.
func New(nc *nats.Conn, opts Options) (*Publisher, error) {
	if nc == nil {
		return nil, errors.New("publish: no NATS connection")
	}
	if opts.AcknowledgementWait < 0 {
		return nil, fmt.Errorf("publish: the acknowledgement wait is %s; it must not be negative", opts.AcknowledgementWait)
	}
	p := &Publisher{
		wait:  cmp.Or(opts.AcknowledgementWait, DefaultAcknowledgementWait),
		clock: cmp.Or[clock.Timeouts](opts.Clock, clock.Real()),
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
	// publish, within the limit that the package's doc names.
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
	// ReasonSubject is a subject that contracts.LegionStateSubject, contracts.LegionWorkerSubject and
	// native.AgentInputSubject do not build, or one past native.SubjectMaxBytes.
	ReasonSubject Reason = "subject"
	// ReasonPublicationID is an id NewPublicationID did not make for the subject: one with another
	// destination, a malformed nonce or no dedupe key.
	ReasonPublicationID Reason = "publication_id"
	// ReasonEnvelope is an envelope that its readers refuse, or whose topic is not the subject.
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
	// ReasonUnavailable is a connection that is closed, draining or lost before the publish goes
	// out, or whose buffer for a reconnect is full: the stream holds nothing of it.
	ReasonUnavailable Reason = "unavailable"
	// ReasonStreamFull is a stream that holds one of its limits and discards new messages.
	ReasonStreamFull Reason = "stream_full"
	// ReasonNoLeader is a "no responders" answer for a subject the stream's configuration captures:
	// no copy of the stream took the publish.
	ReasonNoLeader Reason = "no_leader"
	// ReasonUnconfirmed is a "no responders" answer whose read of the stream's configuration failed
	// or did not end within the wait, a stream that is not there and a grant that does not hold the
	// read among the reasons.
	ReasonUnconfirmed Reason = "unconfirmed"
	// ReasonInProcess is a publish under an id the stream still has in process from an earlier
	// publish, which answers as a duplicate once that publish is stored.
	ReasonInProcess Reason = "in_process"
	// ReasonStreamError is any other answer of the stream's that stored nothing.
	ReasonStreamError Reason = "stream_error"
	// ReasonNoAcknowledgement is a publish whose acknowledgement did not arrive within the wait,
	// whose connection was lost while it waited, that something else than the stream answered, or
	// whose send failed for a reason no other names. The stream may hold it.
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
	return fmt.Sprintf("publish: %s not confirmed as stored (%s): %v", e.Subject, e.Reason, e.Err)
}

func (e *Outage) Unwrap() error { return e.Err }

const (
	codeHeaderExceedsMaximum jetstream.ErrorCode = 10097
	codeStreamNotMatch       jetstream.ErrorCode = 10060
	codeStoreFailed          jetstream.ErrorCode = 10077
	codeDuplicateInProcess   jetstream.ErrorCode = 10158
)

const storeMessageTooLarge = "message too large"

var limitsReached = []string{
	"maximum messages exceeded",
	"maximum bytes exceeded",
	"maximum messages per subject exceeded",
}

// Stored publishes env to subject, under id as its Nats-Msg-Id and Nats-Expected-Stream set to
// ENVOY_NOTIFICATIONS (bus.Stream), and answers the stream's acknowledgement (the package's doc
// names every answer). subject must be one contracts.LegionStateSubject, contracts.LegionWorkerSubject
// or native.AgentInputSubject built, id one NewPublicationID made for it, and env an envelope that its
// readers take with subject as its topic; anything else is a *Refused before anything is published.
//
// A call ends when ctx or the Publisher's acknowledgement wait does, also while nats.go is stuck in
// a write or a dial, which hold the connection's lock and read no context. The send then ends on its
// own and keeps the subject's turn until it has, so it never overlaps a later call. nats.go's own
// retry after a "no responders" answer is off: it would wait on the wall clock, and the read of the
// stream's configuration says what that answer means.
func (p *Publisher) Stored(ctx context.Context, subject string, id PublicationID, env listenerwire.Envelope) (Stored, error) {
	if err := checkSubject(subject); err != nil {
		return Stored{}, &Refused{Reason: ReasonSubject, Subject: subject, Err: err}
	}
	if _, _, err := id.split(subject); err != nil {
		return Stored{}, &Refused{Reason: ReasonPublicationID, Subject: subject, Err: err}
	}
	body, err := envelopeBody(subject, env)
	if err != nil {
		return Stored{}, &Refused{Reason: ReasonEnvelope, Subject: subject, Err: err}
	}
	return p.publish(ctx, subject, string(id), body)
}

func (p *Publisher) publish(ctx context.Context, subject, msgID string, body []byte) (Stored, error) {
	type answer struct {
		stored Stored
		err    error
	}
	waited, release := clock.WithShownTimeout(p.clock, ctx, p.wait)
	answered, wait := make(chan answer, 1), new(refusalWait)
	go func() {
		defer release()
		stored, err := p.send(waited, wait, subject, msgID, body)
		answered <- answer{stored, err}
	}()
	select {
	case a := <-answered:
		return a.stored, a.err
	case <-waited.Done():
	}
	select {
	case a := <-answered:
		return a.stored, a.err
	default:
	}
	return Stored{}, wait.atTheEnd(subject, waited.Err())
}

func (p *Publisher) send(ctx context.Context, wait *refusalWait, subject, msgID string, body []byte) (Stored, error) {
	wait.ctx, wait.cancel = context.WithCancel(ctx)
	defer wait.cancel()
	if err := p.calls.begin(subject, wait); err != nil {
		return Stored{}, failure(subject, err)
	}
	open := !p.calls.conn.IsClosed()
	ack, err := p.js.PublishMsg(wait.ctx, &nats.Msg{
		Subject: subject,
		Header:  nats.Header{jetstream.MsgIDHeader: {msgID}, jetstream.ExpectedStreamHeader: {bus.Stream}},
		Data:    body,
	}, jetstream.WithRetryAttempts(0))
	if err == nil && (ack.Stream != bus.Stream || ack.Sequence == 0) {
		err = fmt.Errorf("%w: stream %q at sequence %d answered for %s", jetstream.ErrInvalidJSAck, ack.Stream, ack.Sequence, bus.Stream)
	}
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
	case errors.Is(err, jetstream.ErrNoStreamResponse):
		wait.noResponders(err)
		return Stored{}, p.confirm(ctx, subject, err)
	}
	return Stored{}, failure(subject, err)
}

func envelopeBody(subject string, env listenerwire.Envelope) ([]byte, error) {
	if env.Topic != subject {
		return nil, fmt.Errorf("the envelope's topic %q is not the subject", env.Topic)
	}
	body, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	if _, err := listenerwire.DecodeEnvelope(body); err != nil {
		return nil, fmt.Errorf("the envelope's readers refuse it: %w", err)
	}
	return body, nil
}

func failure(subject string, err error) error {
	var answered *jetstream.APIError
	switch {
	case errors.Is(err, nats.ErrMaxPayload):
		return &Refused{Reason: ReasonTooLarge, Subject: subject, Err: err}
	case errors.As(err, &answered):
		return streamAnswer(subject, answered.ErrorCode, answered.Description, err)
	case errors.Is(err, nats.ErrConnectionClosed), errors.Is(err, nats.ErrConnectionDraining),
		errors.Is(err, nats.ErrDisconnected), errors.Is(err, nats.ErrReconnectBufExceeded), errors.Is(err, nats.ErrNoServers):
		return &Outage{Reason: ReasonUnavailable, Subject: subject, Err: err}
	}
	return &Outage{Reason: ReasonNoAcknowledgement, Subject: subject, Err: err}
}

func streamAnswer(subject string, code jetstream.ErrorCode, description string, err error) error {
	switch code {
	case jetstream.JSErrCodeStreamMessageExceedsMaximum, codeHeaderExceedsMaximum:
		return &Refused{Reason: ReasonTooLarge, Subject: subject, Err: err}
	case codeStreamNotMatch:
		return &Refused{Reason: ReasonUncaptured, Subject: subject, Err: err}
	case codeStoreFailed:
		if description == storeMessageTooLarge {
			return &Refused{Reason: ReasonTooLarge, Subject: subject, Err: err}
		}
		if slices.Contains(limitsReached, description) {
			return &Outage{Reason: ReasonStreamFull, Subject: subject, Err: err}
		}
	case codeDuplicateInProcess:
		return &Outage{Reason: ReasonInProcess, Subject: subject, Err: err}
	}
	return &Outage{Reason: ReasonStreamError, Subject: subject, Err: err}
}

const streamInfoSubject = "$JS.API.STREAM.INFO." + bus.Stream

func unconfirmed(subject string, answer, err error) error {
	return &Outage{Reason: ReasonUnconfirmed, Subject: subject,
		Err: fmt.Errorf("%w, and the read of stream %s's configuration failed: %w", answer, bus.Stream, err)}
}

func (p *Publisher) confirm(ctx context.Context, subject string, answer error) error {
	wait := new(refusalWait)
	wait.ctx, wait.cancel = context.WithCancel(ctx)
	defer wait.cancel()
	err := p.calls.begin(streamInfoSubject, wait)
	var stream jetstream.Stream
	if err == nil {
		stream, err = p.js.Stream(wait.ctx, bus.Stream)
		if violation := p.calls.end(streamInfoSubject, wait, err); violation != nil {
			err = violation
		}
	}
	if err != nil {
		return unconfirmed(subject, answer, err)
	}
	captured := stream.CachedInfo().Config
	if err := bus.RefuseOtherStream(bus.Stream, captured.Name); err != nil {
		return unconfirmed(subject, answer, err)
	}
	subjects := captured.Subjects
	if !slices.ContainsFunc(subjects, func(pattern string) bool { return bus.SubjectContains(pattern, subject) }) {
		return &Refused{Reason: ReasonUncaptured, Subject: subject,
			Err: fmt.Errorf("%w: stream %s captures %s, and not the subject", answer, bus.Stream, strings.Join(subjects, ", "))}
	}
	return &Outage{Reason: ReasonNoLeader, Subject: subject,
		Err: fmt.Errorf("%w: stream %s captures the subject, and no copy of it took the publish", answer, bus.Stream)}
}

func checkSubject(subject string) error {
	if len(subject) > native.SubjectMaxBytes {
		return fmt.Errorf("the subject has %d bytes, more than %d", len(subject), native.SubjectMaxBytes)
	}
	tokens := strings.Split(subject, ".")
	if len(tokens) == 4 {
		token := tokens[2]
		lanes := []string{contracts.LegionStateSubject(token), contracts.LegionWorkerSubject(token)}
		if projectToken, err := listenerwire.LegionProjectToken(token); err == nil && projectToken == token && slices.Contains(lanes, subject) {
			return nil
		}
	}
	if native.ParseAgentInputSubject(subject).Class == native.AgentInputInFamily {
		return nil
	}
	return fmt.Errorf("%q is no Legion project's state or worker lane, and no subject of its agent-input family", subject)
}
