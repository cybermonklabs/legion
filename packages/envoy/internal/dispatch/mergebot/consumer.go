//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7180
package mergebot

import (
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

type RunnerEventStore interface {
	CountRunnerEventFailure(ctx context.Context, streamID string, sequence uint64) (int, error)
	ApplyRunnerEvent(ctx context.Context, streamID string, sequence uint64, runID, event string, apply func(context.Context, pgx.Tx) error) (bool, error)
	ParkRunnerEvent(ctx context.Context, streamID string, sequence uint64, subject string, payload []byte, lastError string, deliveries uint64) error
	ParkedRunnerEvent(ctx context.Context, streamID string, sequence uint64) (string, []byte, error)
	ReplayParkedRunnerEvent(ctx context.Context, streamID string, sequence uint64, runID, event string, apply func(context.Context, pgx.Tx) error) (bool, error)
}

type RunnerConsumerSettings struct {
	ProjectToken string
	Repositories []string
	AckWait      time.Duration
	Parked       *metrics.Counter
}

const (
	poisonBound     = 3
	applyRetryDelay = 10 * time.Second
	handlerDeadline = 20 * time.Second
)

const (
	pullRetryFirst = 100 * time.Millisecond
	pullRetryMax   = 5 * time.Second
)

type RunnerConsumerEvent struct {
	Envelope listenerwire.Envelope
	Runner   *runner.Event
}

type RunnerEventHandler func(context.Context, pgx.Tx, RunnerConsumerEvent) error

type RunnerConsumer struct {
	js             natsgo.JetStreamContext
	store          RunnerEventStore
	projectToken   string
	ackWait        time.Duration
	filters        []string
	repositories   map[string]struct{}
	parked         *metrics.Counter
	handlerTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	nakWithDelay   func(*natsgo.Msg, time.Duration, ...natsgo.AckOpt) error

	mu       sync.RWMutex
	handlers map[string][]RunnerEventHandler
	sub      *natsgo.Subscription
	streamID string
}

func NewRunnerConsumer(js natsgo.JetStreamContext, store RunnerEventStore, settings RunnerConsumerSettings) (*RunnerConsumer, error) {
	if js == nil || store == nil || !runner.ValidProjectToken(settings.ProjectToken) {
		return nil, errors.New("runner consumer needs a JetStream client, store and project token")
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
	filters := []string{contracts.MergeBotRunSubject(settings.ProjectToken, ">")}
	return &RunnerConsumer{
		js: js, store: store, projectToken: settings.ProjectToken, ackWait: settings.AckWait,
		filters: filters, repositories: repositories, parked: settings.Parked,
		handlerTimeout: context.WithTimeout, nakWithDelay: (*natsgo.Msg).NakWithDelay,
		handlers: make(map[string][]RunnerEventHandler),
	}, nil
}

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

func (c *RunnerConsumer) Bind(ctx context.Context) error {
	info, err := c.js.ConsumerInfo(bus.Stream, bus.DispatchMergeBotRunnerDurable, natsgo.Context(ctx))
	if errors.Is(err, natsgo.ErrConsumerNotFound) {
		config := natsgo.ConsumerConfig{
			Durable: bus.DispatchMergeBotRunnerDurable, FilterSubjects: slices.Clone(c.filters),
			AckPolicy: natsgo.AckExplicitPolicy, AckWait: c.ackWait, MaxAckPending: 1, MaxDeliver: -1,
		}
		info, err = c.js.AddConsumer(bus.Stream, &config, natsgo.Context(ctx))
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
			info, err = c.js.UpdateConsumer(bus.Stream, &config, natsgo.Context(ctx))
		}
	}
	if err != nil {
		return fmt.Errorf("bind runner durable: %w", err)
	}
	sub, err := c.js.PullSubscribe(info.Config.FilterSubject, "", natsgo.Bind(bus.Stream, bus.DispatchMergeBotRunnerDurable), natsgo.Context(ctx))
	if err != nil {
		return fmt.Errorf("subscribe to runner durable: %w", err)
	}
	stream, err := c.js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		_ = sub.Unsubscribe()
		return fmt.Errorf("read the runner durable's stream identity: %w", err)
	}
	streamID := stream.Config.Metadata[bus.StreamIDMetadataKey]
	if streamID == "" {
		_ = sub.Unsubscribe()
		return bus.ErrNoStreamID
	}
	c.mu.Lock()
	old := c.sub
	c.sub, c.streamID = sub, streamID
	c.mu.Unlock()
	if old != nil {
		_ = old.Unsubscribe()
	}
	return nil
}

func (c *RunnerConsumer) Close() error {
	c.mu.Lock()
	sub := c.sub
	c.sub = nil
	c.mu.Unlock()
	if sub != nil {
		return sub.Unsubscribe()
	}
	return nil
}

type applyError struct{ err error }

func (e applyError) Error() string { return e.err.Error() }
func (e applyError) Unwrap() error { return e.err }

type eventError struct{ err error }

func (e eventError) Error() string { return e.err.Error() }
func (e eventError) Unwrap() error { return e.err }

var errAck = errors.New("acknowledge the runner event")

var errStream = errors.New("the runner durable's stream")

func (c *RunnerConsumer) ReadOne(ctx context.Context) error {
	c.mu.RLock()
	sub, streamID := c.sub, c.streamID
	c.mu.RUnlock()
	if sub == nil {
		return errors.New("runner durable is not bound")
	}
	messages, err := sub.Fetch(1, natsgo.Context(ctx))
	if err != nil {
		return err
	}
	if len(messages) != 1 {
		return errors.New("runner durable returned no message")
	}
	msg := messages[0]
	stream, err := c.js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		_ = msg.Nak()
		return errors.Join(errStream, fmt.Errorf("read its identity: %w", err))
	}
	if id := stream.Config.Metadata[bus.StreamIDMetadataKey]; id != streamID {
		_ = msg.Nak()
		return errors.Join(errStream, fmt.Errorf("has the identity %q, not the bound %q", id, streamID))
	}
	if err := c.Apply(ctx, msg); err != nil {
		return c.applyFailed(ctx, msg, err)
	}
	if err := msg.AckSync(natsgo.Context(ctx)); err != nil {
		return errors.Join(errAck, err)
	}
	return nil
}

func (c *RunnerConsumer) applyFailed(ctx context.Context, msg *natsgo.Msg, applyErr error) error {
	metadata, err := msg.Metadata()
	if err != nil {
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
		return applyError{applyErr}
	}
	if err := c.store.ParkRunnerEvent(ctx, streamID, sequence, msg.Subject, msg.Data, applyErr.Error(), metadata.NumDelivered); err != nil {
		_ = c.nakWithDelay(msg, applyRetryDelay)
		return applyError{errors.Join(applyErr, fmt.Errorf("park the event: %w", err))}
	}
	c.parked.Inc()
	slog.Error("merge bot runner events: an event failed its apply too often and is parked; the events behind it are read on",
		"subject", msg.Subject, "stream_id", streamID, "stream_sequence", sequence, "failures", failures, "deliveries", metadata.NumDelivered, "error", applyErr)
	if err := msg.AckSync(natsgo.Context(ctx)); err != nil {
		return errors.Join(errAck, err)
	}
	return nil
}

func (c *RunnerConsumer) ReplayParked(ctx context.Context, streamID string, streamSequence uint64) (bool, error) {
	subject, payload, err := c.store.ParkedRunnerEvent(ctx, streamID, streamSequence)
	if err != nil {
		return false, err
	}
	var envelope listenerwire.Envelope
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return false, fmt.Errorf("decode the parked runner envelope: %w", err)
	}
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

func storeFailure(tx pgx.Tx, err error) bool {
	if conn := tx.Conn(); conn != nil && conn.IsClosed() {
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

func (c *RunnerConsumer) Run(ctx context.Context) error {
	defer c.Close()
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
				slog.Warn("merge bot runner events: an event failed to apply; the durable delivers it again", "error", err)
				continue
			case !errors.Is(err, errAck) && !errors.Is(err, errStream) && (errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, context.DeadlineExceeded)):
				continue
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("merge bot runner events: the durable cannot be read; it is bound again after a wait", "error", err, "wait", wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait, bound = min(2*wait, pullRetryMax), false
	}
}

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
