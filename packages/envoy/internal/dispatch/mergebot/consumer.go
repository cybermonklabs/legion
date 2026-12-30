//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7180
package mergebot

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsconn"
)

// RunnerEventStore commits the handlers, identity and stream position in one transaction. The
// position is a sequence of the stream whose identity (bus.StreamIDMetadataKey) streamID is, and a
// parked event is named by its stream's identity and its sequence there, since a stream created
// again numbers its messages from 1.
type RunnerEventStore interface {
	// CountRunnerEventFailure counts one failed apply, in its decode or a handler, of the message at
	// sequence of the stream streamID, in a row every reader of the durable shares, and answers the
	// count; another sequence or stream starts it again.
	CountRunnerEventFailure(ctx context.Context, streamID string, sequence uint64) (int, error)
	ApplyRunnerEvent(ctx context.Context, streamID string, sequence uint64, runID, event string, apply func(context.Context, pgx.Tx) error) (bool, error)
	// ParkRunnerEvent records a message whose apply failed, with its subject, payload, delivery
	// count and last error, and moves the position past it, in one transaction.
	ParkRunnerEvent(ctx context.Context, streamID string, sequence uint64, subject string, payload []byte, lastError string, deliveries uint64) error
	// ParkedRunnerEvent answers a parked message's subject and payload.
	ParkedRunnerEvent(ctx context.Context, streamID string, sequence uint64) (string, []byte, error)
	// ReplayParkedRunnerEvent removes a parked message, writes its identity row and runs apply, in
	// one transaction; it answers false, with the row removed, for an identity applied already.
	ReplayParkedRunnerEvent(ctx context.Context, streamID string, sequence uint64, runID, event string, apply func(context.Context, pgx.Tx) error) (bool, error)
}

// RunnerConsumerSettings supplies the deployment's project token and repositories whose runner
// setting is shadow or runner. Repository names are matched case-insensitively against payloads.
// Parked counts the events parked after their last failed apply; nil counts nothing. Logger takes the
// consumer's lines; nil is slog's default as NewRunnerConsumer finds it.
type RunnerConsumerSettings struct {
	ProjectToken string
	Repositories []string
	AckWait      time.Duration
	Parked       *metrics.Counter
	Logger       *slog.Logger
}

// An event whose apply fails in its decode or in a handler is sent back to the durable, to be
// delivered again after applyRetryDelay, and parked once poisonBound of its applies failed so. Each
// handler call runs under handlerDeadline. With one message in flight (MaxAckPending 1), an event
// behind a poisoned one waits at most poisonBound x (handlerDeadline + applyRetryDelay), 90 s. The
// failure count is the consumer's own, kept per stream sequence, not JetStream's delivery count: a
// store error, Postgres unreachable among them, is sent back after the same delay and never counts,
// so an outage parks nothing.
const (
	poisonBound     = 3
	applyRetryDelay = 10 * time.Second
	handlerDeadline = 20 * time.Second
	readWait        = 5 * time.Second
)

// Run waits before it binds and pulls again after a failed pull: pullRetryFirst at first, doubled
// after each failure up to pullRetryMax, and pullRetryFirst again after a message.
const (
	pullRetryFirst = 100 * time.Millisecond
	pullRetryMax   = 5 * time.Second
)

// RunnerConsumerEvent is one of the runner's run events: started, finished or unavailable. Test
// output reaches its readers through Bazel's Build Event Protocol upload, so the durable reads no
// runner-results.yaml workflow envelope and no published event (INFRA-6469 root plan v301).
type RunnerConsumerEvent struct {
	Envelope listenerwire.Envelope
	Runner   *runner.Event
}

// RunnerEventHandler writes its effects through tx. It must not commit or roll back tx.
type RunnerEventHandler func(context.Context, pgx.Tx, RunnerConsumerEvent) error

// RunnerConsumer binds the merge bot's durable pull consumer and applies registered handlers.
type RunnerConsumer struct {
	conn           *natsgo.Conn
	js             natsgo.JetStreamContext
	store          RunnerEventStore
	projectToken   string
	ackWait        time.Duration
	filters        []string
	repositories   map[string]struct{}
	parked         *metrics.Counter
	logger         *slog.Logger
	own            *natsconn.OwnDeliveries
	readWait       time.Duration
	handlerTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	nakWithDelay   func(*natsgo.Msg, time.Duration, ...natsgo.AckOpt) error

	mu       sync.RWMutex
	handlers map[string][]RunnerEventHandler
	// streamID is the identity of the stream the bound durable reads, read after the bind and checked
	// against each message's stream before its apply (ReadOne).
	streamID string
}

// NewRunnerConsumer builds the filter without contacting NATS.
func NewRunnerConsumer(conn *natsgo.Conn, js natsgo.JetStreamContext, store RunnerEventStore, settings RunnerConsumerSettings) (*RunnerConsumer, error) {
	if conn == nil || js == nil || store == nil || !runner.ValidProjectToken(settings.ProjectToken) {
		return nil, errors.New("runner consumer needs a NATS connection, its JetStream client, a store and a project token")
	}
	if settings.AckWait == 0 {
		settings.AckWait = 2 * time.Minute
	}
	if settings.AckWait < 0 {
		return nil, errors.New("runner consumer acknowledgement wait must be positive")
	}
	repositories := make(map[string]struct{}, len(settings.Repositories))
	for _, repo := range settings.Repositories {
		if !runner.ValidRepository(repo) {
			return nil, fmt.Errorf("invalid runner consumer repository %q", repo)
		}
		repositories[strings.ToLower(repo)] = struct{}{}
	}
	logger := cmp.Or(settings.Logger, slog.Default())
	// The durable's one filter is the deployment's run subject, kept as FilterSubjects (Bind).
	filters := []string{contracts.MergeBotRunSubject(settings.ProjectToken, ">")}
	return &RunnerConsumer{
		conn: conn, js: js, store: store, projectToken: settings.ProjectToken, ackWait: settings.AckWait,
		filters: filters, repositories: repositories, parked: settings.Parked, logger: logger,
		own:      natsconn.NewOwnDeliveries(bus.Stream, bus.DispatchMergeBotRunnerDurable, logger, clock.Real()),
		readWait: readWait, handlerTimeout: context.WithTimeout, nakWithDelay: (*natsgo.Msg).NakWithDelay,
		handlers: make(map[string][]RunnerEventHandler),
	}, nil
}

// Register adds a handler for started, finished or unavailable. All handlers for one message run
// in registration order in the same transaction.
func (c *RunnerConsumer) Register(kind string, handler RunnerEventHandler) error {
	switch runner.EventKind(kind) {
	case runner.EventStarted, runner.EventFinished, runner.EventUnavailable:
	default:
		return fmt.Errorf("unknown runner consumer event %q", kind)
	}
	if handler == nil {
		return errors.New("runner consumer handler is nil")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handlers[kind] = append(c.handlers[kind], handler)
	return nil
}

// Bind creates the durable only when absent, updates changed filters in place and binds to it. It
// never deletes the durable, including at a restart or a takeover. The durable delivers a message
// without limit (MaxDeliver -1), so a failed apply is retried until ReadOne parks it.
func (c *RunnerConsumer) Bind(ctx context.Context) error {
	info, err := c.js.ConsumerInfo(bus.Stream, bus.DispatchMergeBotRunnerDurable, natsgo.Context(ctx))
	eventline.APIError("RunnerConsumer.Bind", "CONSUMER.INFO", err)
	if errors.Is(err, natsgo.ErrConsumerNotFound) {
		config := natsgo.ConsumerConfig{
			Durable: bus.DispatchMergeBotRunnerDurable, FilterSubjects: slices.Clone(c.filters),
			AckPolicy: natsgo.AckExplicitPolicy, AckWait: c.ackWait, MaxAckPending: 1, MaxDeliver: -1,
		}
		_, err = c.js.AddConsumer(bus.Stream, &config, natsgo.Context(ctx))
		eventline.APIError("RunnerConsumer.Bind", "CONSUMER.CREATE", err)
	} else if err == nil {
		if info.Config.DeliverSubject != "" || info.Config.AckPolicy != natsgo.AckExplicitPolicy {
			return errors.New("runner durable is not an explicitly acknowledged pull consumer")
		}
		config := info.Config
		if config.FilterSubject != "" || !slices.Equal(config.FilterSubjects, c.filters) || config.AckWait != c.ackWait || config.MaxAckPending != 1 || config.MaxDeliver != -1 {
			config.FilterSubject = ""
			config.FilterSubjects = slices.Clone(c.filters)
			config.AckWait = c.ackWait
			config.MaxAckPending = 1
			config.MaxDeliver = -1
			_, err = c.js.UpdateConsumer(bus.Stream, &config, natsgo.Context(ctx))
			eventline.APIError("RunnerConsumer.Bind", "CONSUMER.CREATE", err)
		}
	}
	if err != nil {
		return fmt.Errorf("bind runner durable: %w", err)
	}
	// The stream's identity is read after the bind, never before. Another reader can still create the
	// durable again on a stream created again while this one stays bound, so ReadOne checks each
	// message's stream against it too.
	stream, err := c.js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	eventline.APIError("RunnerConsumer.Bind", "STREAM.INFO", err)
	if err != nil {
		return fmt.Errorf("read the runner durable's stream identity: %w", err)
	}
	streamID := stream.Config.Metadata[bus.StreamIDMetadataKey]
	if streamID == "" {
		return bus.ErrNoStreamID
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.streamID = streamID
	return nil
}

// applyError is a message's failed apply, which ReadOne has returned to the durable to be
// delivered again: Run reads on at once, with no wait and no bind of its own.
type applyError struct{ err error }

func (e applyError) Error() string { return e.err.Error() }
func (e applyError) Unwrap() error { return e.err }

// eventError is a failed apply of the event itself, in its decode or in a handler, which counts
// toward poisonBound. Any other failed apply is the store's and never counts.
type eventError struct{ err error }

func (e eventError) Error() string { return e.err.Error() }
func (e eventError) Unwrap() error { return e.err }

// errAck marks a failed acknowledgement of a message whose apply committed: the durable delivers it
// again after its acknowledgement wait, at or below the position, where it changes nothing.
var errAck = errors.New("acknowledge the runner event")

// errStream marks a message ReadOne sent back because its stream's identity could not be read or is
// not the one this reader bound to: Run binds again after a wait.
var errStream = errors.New("the runner durable's stream")

// ReadOne reads one message, applies it and acknowledges it only after the apply commits. A message
// of a stream whose identity is not the bound one, which another reader's bind on a stream created
// again can serve, goes back to the durable at once and answers errStream. A message that another
// consumer delivered is left as it is (bus.PullOwn). Where none came in time, ReadOne answers
// nats.ErrTimeout or its context's error. A failed apply returns the message to the durable, to be
// delivered again after applyRetryDelay, and answers an applyError; once poisonBound of its applies
// failed in its decode or a handler, counted in the store across every reader, the message is
// parked with its last error and acknowledged, and ReadOne answers nil.
func (c *RunnerConsumer) ReadOne(ctx context.Context) error {
	c.mu.RLock()
	streamID := c.streamID
	c.mu.RUnlock()
	if streamID == "" {
		return errors.New("runner durable is not bound")
	}
	wait := c.readWait
	if deadline, ok := ctx.Deadline(); ok {
		wait = time.Until(deadline)
	}
	var msg *natsgo.Msg
	if err := bus.PullOwn(ctx, c.conn, clock.Real(), c.own, 1, wait, func(next *natsgo.Msg, _ *natsgo.MsgMetadata) { msg = next }); err != nil {
		return err
	}
	if msg == nil {
		return natsgo.ErrTimeout
	}
	stream, err := c.js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	eventline.APIError("RunnerConsumer.ReadOne", "STREAM.INFO", err)
	if err != nil {
		nakRunnerEvent(msg)
		return errors.Join(errStream, fmt.Errorf("read its identity: %w", err))
	}
	if id := stream.Config.Metadata[bus.StreamIDMetadataKey]; id != streamID {
		nakRunnerEvent(msg)
		return errors.Join(errStream, fmt.Errorf("has the identity %q, not the bound %q", id, streamID))
	}
	if err := c.Apply(ctx, msg); err != nil {
		return c.applyFailed(ctx, msg, err)
	}
	if err := msg.AckSync(natsgo.Context(ctx)); err != nil {
		return errors.Join(errAck, err)
	}
	metadata, _ := msg.Metadata()
	eventline.NewDurableAck(bus.DispatchMergeBotRunnerDurable, msg.Subject, metadata, eventline.AckAck).Write()
	return nil
}

func nakRunnerEvent(msg *natsgo.Msg) {
	if msg.Nak() == nil {
		metadata, _ := msg.Metadata()
		eventline.NewDurableAck(bus.DispatchMergeBotRunnerDurable, msg.Subject, metadata, eventline.AckNak).Write()
	}
}

// applyFailed returns msg, whose apply failed with applyErr, to the durable after applyRetryDelay,
// or parks and acknowledges it once poisonBound of its applies failed in its decode or a handler. A
// store error never counts, a count that cannot be written is one, and a park that fails returns the
// message too.
func (c *RunnerConsumer) applyFailed(ctx context.Context, msg *natsgo.Msg, applyErr error) error {
	metadata, err := msg.Metadata()
	if err != nil {
		// Without its sequence, the message waits out the durable's acknowledgement wait.
		return applyError{errors.Join(applyErr, err)}
	}
	sequence := metadata.Sequence.Stream
	c.mu.RLock()
	streamID := c.streamID
	c.mu.RUnlock()
	failures := 0
	if errors.As(applyErr, new(eventError)) {
		counted, err := c.store.CountRunnerEventFailure(ctx, streamID, sequence)
		if err != nil {
			applyErr = errors.Join(applyErr, fmt.Errorf("count the failure: %w", err))
		} else {
			failures = counted
		}
	}
	if failures < poisonBound {
		if err := c.nakWithDelay(msg, applyRetryDelay); err != nil {
			return applyError{errors.Join(applyErr, fmt.Errorf("return the event to the durable: %w", err))}
		}
		eventline.NewDurableAck(bus.DispatchMergeBotRunnerDurable, msg.Subject, metadata, eventline.AckNak).Write()
		return applyError{applyErr}
	}
	if err := c.store.ParkRunnerEvent(ctx, streamID, sequence, msg.Subject, msg.Data, applyErr.Error(), metadata.NumDelivered); err != nil {
		if c.nakWithDelay(msg, applyRetryDelay) == nil {
			eventline.NewDurableAck(bus.DispatchMergeBotRunnerDurable, msg.Subject, metadata, eventline.AckNak).Write()
		}
		return applyError{errors.Join(applyErr, fmt.Errorf("park the event: %w", err))}
	}
	c.parked.Inc()
	c.logger.Error("merge bot runner events: an event failed its apply too often and is parked; the events behind it are read on",
		"subject", msg.Subject, "stream_id", streamID, "stream_sequence", sequence, "failures", failures, "deliveries", metadata.NumDelivered, "error", applyErr)
	if err := msg.AckSync(natsgo.Context(ctx)); err != nil {
		return errors.Join(errAck, err)
	}
	eventline.NewDurableAck(bus.DispatchMergeBotRunnerDurable, msg.Subject, metadata, eventline.AckGiveUp).Write()
	return nil
}

// ReplayParked applies the event parked at streamSequence of the stream whose identity is streamID
// again, through the same handlers, once its cause is removed: its identity row, the handlers'
// writes and the parked row's removal commit in one transaction, and a failure leaves it parked. It
// answers false, with the parked row removed, for an event whose identity is applied already. Its
// HTTP route is t-re-shadow's, where the server first holds a RunnerConsumer.
func (c *RunnerConsumer) ReplayParked(ctx context.Context, streamID string, streamSequence uint64) (bool, error) {
	subject, payload, err := c.store.ParkedRunnerEvent(ctx, streamID, streamSequence)
	if err != nil {
		return false, err
	}
	var envelope listenerwire.Envelope
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return false, fmt.Errorf("decode the parked runner envelope: %w", err)
	}
	// A runner event's Nats-Msg-Id is its source_event_id, which decode checks against the payload.
	msg := &natsgo.Msg{Subject: subject, Data: payload, Header: natsgo.Header{natsgo.MsgIdHdr: {envelope.SourceEventID}}}
	event, kind, runID, identity, err := c.decode(msg)
	if err != nil {
		return false, fmt.Errorf("decode the parked runner event: %w", err)
	}
	c.mu.RLock()
	handlers := c.handlers[kind]
	c.mu.RUnlock()
	return c.store.ReplayParkedRunnerEvent(ctx, streamID, streamSequence, runID, identity, c.handle(kind, handlers, event))
}

// handle runs kind's handlers on event in tx, each under handlerDeadline. Their failures, and a
// kind with no handler, are the event's (eventError), except a database fault before the deadline
// (storeFailure), which is the store's and never counts toward poisonBound.
func (c *RunnerConsumer) handle(kind string, handlers []RunnerEventHandler, event RunnerConsumerEvent) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if len(handlers) == 0 {
			return eventError{fmt.Errorf("no runner consumer handler for %s", kind)}
		}
		for _, handler := range handlers {
			handlerCtx, cancel := c.handlerTimeout(ctx, handlerDeadline)
			err := handler(handlerCtx, tx, event)
			expired := handlerCtx.Err() != nil
			cancel()
			if err != nil {
				if !expired && storeFailure(tx, err) {
					return err
				}
				return eventError{err}
			}
		}
		return nil
	}
}

// storeFailure reports whether a handler's error is the database's rather than the event's: its
// connection is gone, or Postgres refused the statement for a reason of its own (connection
// exception 08, transaction rollback 40, insufficient resources 53, operator intervention 57,
// system error 58).
func storeFailure(tx pgx.Tx, err error) bool {
	if store.ConnClosed(tx) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && len(pgErr.Code) == 5 {
		switch pgErr.Code[:2] {
		case "08", "40", "53", "57", "58":
			return true
		}
	}
	return false
}

// Run binds and reads until ctx ends, and answers ctx's error. A failed apply is retried and parked
// by ReadOne, and Run reads on at once; a bound reader's pull that ends with no message is no
// failure. Any other failure, of the bind or the pull or an acknowledgement, or a message of
// another stream (a consumer leader change, a closed connection, a durable deleted or created again
// with its stream), is logged once at WARN and followed by a wait and a new bind: the wait is
// pullRetryFirst, doubled after each failure up to pullRetryMax, and pullRetryFirst again after a
// message. A pull whose connection was lost gets no message until its time ends. A bind creates the
// durable when it is absent, never deletes it, and reads the stream's identity again.
func (c *RunnerConsumer) Run(ctx context.Context) error {
	wait, bound := pullRetryFirst, false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		if !bound {
			if err = c.Bind(ctx); err == nil {
				bound = true
			}
		}
		if bound {
			err = c.ReadOne(ctx)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var failed applyError
			switch {
			case err == nil:
				wait = pullRetryFirst
				continue
			case errors.As(err, &failed):
				c.logger.Warn("merge bot runner events: an event failed to apply; the durable delivers it again", "error", err)
				continue
			case !errors.Is(err, errAck) && !errors.Is(err, errStream) && (errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, context.DeadlineExceeded)):
				continue
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.logger.Warn("merge bot runner events: the durable cannot be read; it is bound again after a wait", "error", err, "wait", wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait, bound = min(2*wait, pullRetryMax), false
	}
}

// Apply commits the matching handlers and the durable's position and event identity together.
// It does not acknowledge the message; ReadOne acknowledges after this method returns.
func (c *RunnerConsumer) Apply(ctx context.Context, msg *natsgo.Msg) error {
	if msg == nil {
		return errors.New("runner consumer received a nil message")
	}
	metadata, err := msg.Metadata()
	if err != nil {
		return fmt.Errorf("read runner message metadata: %w", err)
	}
	event, kind, runID, identity, err := c.decode(msg)
	if errors.Is(err, errRunnerRepositoryDisabled) {
		return nil
	}
	if err != nil {
		return eventError{err}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.streamID == "" {
		return errors.New("runner durable is not bound")
	}
	_, err = c.store.ApplyRunnerEvent(ctx, c.streamID, metadata.Sequence.Stream, runID, identity, c.handle(kind, c.handlers[kind], event))
	return err
}

var errRunnerRepositoryDisabled = errors.New("runner event repository is not enabled")

func (c *RunnerConsumer) enabledRepository(repo string) bool {
	_, ok := c.repositories[strings.ToLower(repo)]
	return ok
}

func (c *RunnerConsumer) decode(msg *natsgo.Msg) (RunnerConsumerEvent, string, string, string, error) {
	var event RunnerConsumerEvent
	if err := json.Unmarshal(msg.Data, &event.Envelope); err != nil {
		return event, "", "", "", fmt.Errorf("decode runner envelope: %w", err)
	}
	if err := event.Envelope.Validate(); err != nil {
		return event, "", "", "", fmt.Errorf("invalid runner envelope: %w", err)
	}
	if event.Envelope.Topic != msg.Subject {
		return event, "", "", "", errors.New("runner envelope topic differs from its subject")
	}
	prefix := contracts.MergeBotRunSubject(c.projectToken, "")
	kind, ok := strings.CutPrefix(msg.Subject, prefix)
	if !ok {
		return event, "", "", "", fmt.Errorf("subject %q is not the deployment's run subject", msg.Subject)
	}
	switch runner.EventKind(kind) {
	case runner.EventStarted, runner.EventFinished, runner.EventUnavailable:
	default:
		return event, "", "", "", fmt.Errorf("unknown runner event %q", kind)
	}
	run, err := runner.UnmarshalPayload(runner.EventKind(kind), []byte(event.Envelope.Payload))
	if err != nil {
		return event, "", "", "", fmt.Errorf("decode runner event: %w", err)
	}
	id := run.SourceEventID()
	if event.Envelope.Source != "envoy" || run.RunID == "" || event.Envelope.SourceEventID != id || msg.Header.Get(natsgo.MsgIdHdr) != id {
		return event, "", "", "", errors.New("runner event identity does not match its envelope and Nats-Msg-Id")
	}
	if run.Repository == "" {
		return event, "", "", "", errors.New("runner event has no repository")
	}
	if !c.enabledRepository(run.Repository) {
		return event, "", "", "", errRunnerRepositoryDisabled
	}
	event.Runner = &run
	return event, kind, run.RunID, strings.TrimPrefix(id, run.RunID+":"), nil
}
