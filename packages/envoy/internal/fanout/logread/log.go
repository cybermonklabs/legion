package logread

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
)

// ErrClosed means the reader has been closed.
var ErrClosed = errors.New("log reader closed")

// DefaultWindow bounds the messages read ahead of Next.
const DefaultWindow = 10000

const (
	pullBatchMessages = 1000
	pullBatchBytes    = 4 << 20
)

// Option configures a reader.
type Option func(*options) error

type options struct {
	window int
	note   func(unanswered.Note)
	dial   bus.DefiniteDial
}

// WithDial is the control's dial option.
func WithDial(dial bus.DefiniteDial) Option {
	return func(o *options) error { o.dial = dial; return nil }
}

// WithWindow limits one reader to between one and DefaultWindow messages read ahead.
func WithWindow(n int) Option {
	return func(o *options) error {
		if n < 1 || n > DefaultWindow {
			return fmt.Errorf("log read window must be between 1 and %d", DefaultWindow)
		}
		o.window = n
		return nil
	}
}

// WithNotes tells note of each wait for a missing answer, each request that ended at its limit, each new
// start and each unknown error, from within Next.
func WithNotes(note func(unanswered.Note)) Option {
	return func(o *options) error { o.note = note; return nil }
}

// Info is the leader's log identity, settings, bounds and clock at one read.
type Info struct {
	LogID       string
	First, Last uint64
	At          time.Time
	Config      jetstream.StreamConfig
}

// Open owns an ephemeral reading from from, inclusive; CheckSettings is separate.
func Open(ctx context.Context, js jetstream.JetStream, stream string, from uint64, opts ...Option) (*Reader, error) {
	if from == 0 {
		return nil, errors.New("log read start must be greater than zero")
	}
	cfg := options{window: DefaultWindow}
	for _, opt := range opts {
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	r := &Reader{js: js, dial: cfg.dial, stream: stream, next: from, window: cfg.window, wait: unanswered.Wait{What: "log", Note: cfg.note}}
	info, err := r.Info(ctx)
	if err != nil {
		return nil, err
	}
	r.logID = info.LogID
	r.ctx, r.cancel = context.WithCancel(context.Background())
	if err := r.createConsumer(ctx); err != nil {
		r.cancel()
		return nil, err
	}
	return r, nil
}

// Next returns only in-order deliveries of this reader's consumer. Of all errors only the few that no
// further request can mend end it: after each other one it reads on, for as long as ctx lives.
func (r *Reader) Next(ctx context.Context) (route.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for {
		m, err := r.read(ctx)
		if err == nil {
			r.wait.End()
			return m, nil
		}
		switch {
		case r.ctx.Err() != nil:
			err = ErrClosed
		case ctx.Err() != nil:
			err = ctx.Err()
		case r.terminal == nil && !oneOf(err, endings):
			r.readOn(ctx, err)
			continue
		}
		r.wait.End()
		return route.Message{}, err
	}
}

func (r *Reader) readOn(ctx context.Context, err error) {
	now := time.Now()
	slog.WarnContext(ctx, "fanout: the log's reader asks again", "stream", r.stream, "next", r.next, "error", err)
	if !unanswered.Is(err) && !oneOf(err, interruptions) {
		r.note(unanswered.Note{Kind: unanswered.Unknown, At: now, Err: err})
	}
	sent := now
	if errors.Is(err, unanswered.ErrLimit) {
		sent = now.Add(-r.js.Options().DefaultTimeout)
	}
	_ = r.wait.Again(ctx, sent, err)
}

func (r *Reader) note(n unanswered.Note) {
	if r.wait.Note != nil {
		n.What = r.wait.What
		r.wait.Note(n)
	}
}

func (r *Reader) read(ctx context.Context) (route.Message, error) {
	for {
		if r.ctx.Err() != nil {
			return route.Message{}, ErrClosed
		}
		if err := ctx.Err(); err != nil {
			return route.Message{}, err
		}
		if r.terminal != nil {
			return route.Message{}, r.terminal
		}
		if r.pending.Seq != 0 {
			if r.pending.Seq > r.next {
				m, err := r.Get(ctx, r.next)
				if errors.Is(err, nats.ErrMsgNotFound) {
					first := r.next
					last := first
					for seq := first + 1; seq < r.pending.Seq; seq++ {
						if _, err := r.Get(ctx, seq); err == nil {
							break
						} else if !errors.Is(err, nats.ErrMsgNotFound) {
							return route.Message{}, err
						}
						last = seq
					}
					r.terminal = &Hole{First: first, Last: last}
					r.endBatch()
					return route.Message{}, r.terminal
				}
				if err != nil {
					return route.Message{}, err
				}
				r.next++
				return m, nil
			}
			if copyrules.OnEnvoyLane(r.pending.Subject) {
				raw, err := r.raw(ctx, r.pending.Seq)
				if errors.Is(err, nats.ErrMsgNotFound) {
					r.terminal = &Hole{First: r.next, Last: r.next}
					r.endBatch()
					return route.Message{}, r.terminal
				}
				if err != nil {
					return route.Message{}, err
				}
				if raw.Subject != r.pending.Subject || raw.Time.UnixNano() != r.pending.StoredAt || !bytes.Equal(raw.Data, r.pending.Data) {
					r.pending = route.Message{}
					r.leaveConsumer()
					return route.Message{}, errChangedMessage
				}
				r.pending.HeaderBlock = raw.Header
			}
			m := r.pending
			r.pending = route.Message{}
			r.next++
			return m, nil
		}
		if r.handle == nil {
			if err := r.createConsumer(ctx); err != nil {
				return route.Message{}, err
			}
			r.note(unanswered.Note{Kind: unanswered.Restarted, At: time.Now()})
		}
		if r.batch == nil {
			fetchCtx, cancel := context.WithCancel(r.ctx)
			r.beforePull = r.js.Conn().LastError()
			batch, err := r.handle.Fetch(min(r.window, pullBatchMessages), jetstream.FetchContext(fetchCtx), jetstream.FetchHeartbeat(time.Second), jetstream.FetchMaxBytes(pullBatchBytes))
			if err != nil {
				cancel()
				r.leaveConsumer()
				return route.Message{}, err
			}
			r.batchCancel = cancel
			r.batch, r.messages = batch, batch.Messages()
		}
		select {
		case <-ctx.Done():
			return route.Message{}, ctx.Err()
		case <-r.ctx.Done():
			return route.Message{}, ErrClosed
		case delivered, ok := <-r.messages:
			if !ok {
				err := r.batch.Error()
				r.endBatch()
				if err == nil {
					r.wait.End()
					continue
				}
				if refused := r.missingRight(r.beforePull, r.api("CONSUMER.MSG.NEXT."+r.stream+"."+r.consumer)); refused != nil {
					err = refused
				}
				r.leaveConsumer()
				return route.Message{}, err
			}
			m, accepted, err := r.accept(delivered)
			if errors.Is(err, errDeliveryOrder) {
				r.leaveConsumer()
				return route.Message{}, err
			}
			if err != nil {
				r.terminal = err
				r.endBatch()
				return route.Message{}, err
			}
			if accepted {
				r.pending = m
			}
		}
	}
}

// Close stops reading and deletes this reader's ephemeral consumer.
func (r *Reader) Close() error {
	r.closeOnce.Do(func() {
		r.cancel()
		r.mu.Lock()
		defer r.mu.Unlock()
		r.endBatch()
		r.pending = route.Message{}
		if r.handle != nil {
			ctx, cancel := context.WithTimeout(context.Background(), r.js.Options().DefaultTimeout)
			defer cancel()
			r.closeErr = r.js.DeleteConsumer(ctx, r.stream, r.consumer)
			if errors.Is(r.closeErr, jetstream.ErrConsumerNotFound) {
				r.closeErr = nil
			}
		}
	})
	return r.closeErr
}

// Info reads the log's identity, bounds and settings at its leader.
func (r *Reader) Info(ctx context.Context) (Info, error) {
	stream, err := ask(ctx, r, func(ctx context.Context) (jetstream.Stream, error) {
		return r.js.Stream(ctx, r.stream)
	}, func(ctx context.Context, conn *nats.Conn) (jetstream.Stream, error) {
		js, err := r.jetStreamOn(conn)
		if err != nil {
			return nil, err
		}
		return js.Stream(ctx, r.stream)
	})
	if err != nil {
		return Info{}, err
	}
	info := stream.CachedInfo()
	if info.Config.Name != r.stream {
		return Info{}, fmt.Errorf("%w: the question for stream %s was answered with %s", bus.ErrOtherAnswer, r.stream, info.Config.Name)
	}
	id := info.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" {
		return Info{}, fmt.Errorf("log %s has no %s identity", r.stream, bus.StreamIDMetadataKey)
	}
	return Info{
		LogID: id, First: info.State.FirstSeq, Last: info.State.LastSeq,
		At: info.TimeStamp, Config: info.Config,
	}, nil
}

// Get reads an exact log message at the leader, never with a direct get.
func (r *Reader) Get(ctx context.Context, seq uint64) (route.Message, error) {
	raw, err := r.raw(ctx, seq)
	if err != nil {
		return route.Message{}, err
	}
	var header nats.Header
	if len(raw.Header) != 0 {
		header, err = nats.DecodeHeadersMsg(raw.Header)
		if err != nil {
			return route.Message{}, fmt.Errorf("%w of %d: %w", errStoredHeader, seq, err)
		}
	}
	m := route.Message{LogID: r.logID, Seq: raw.Sequence, StoredAt: raw.Time.UnixNano(), Subject: raw.Subject, Header: header, Data: raw.Data}
	if copyrules.OnEnvoyLane(m.Subject) {
		m.HeaderBlock = raw.Header
	}
	return m, nil
}

var (
	errDeliveryOrder  = errors.New("delivery out of order")
	errStoredHeader   = errors.New("unreadable stored header")
	errChangedMessage = errors.New("the log's leader holds another message under the number of a delivered one")
	errMadeAside      = errors.New("the consumer was made on a connection of its own, which closed")
)

var endings = []error{jetstream.ErrStreamNotFound, nats.ErrPermissionViolation, nats.ErrConnectionClosed, errStoredHeader}

var interruptions = []error{
	jetstream.ErrNoHeartbeat, jetstream.ErrConsumerDeleted, jetstream.ErrConsumerNotFound, jetstream.ErrConsumerLeadershipChanged,
	jetstream.ErrServerShutdown, jetstream.ErrBatchCompleted, errDeliveryOrder,
}

func oneOf(err error, of []error) bool {
	return slices.ContainsFunc(of, func(one error) bool { return errors.Is(err, one) })
}

// ask sends request within the client's limit. Where it goes unanswered and the connection reported the
// server's refusal of a publish while it waited, the refusal may be its own: the server names the
// refused subject alone, and other senders share the connection, so the refusal can be another send's,
// or another refusal can have taken its place as the connection's last error. Only again, the same
// request on a connection of its own (bus.DefiniteOn), says: its answer is the request's answer, and its
// refusal is the request's own, which ends the reading. Any other outcome of again leaves the request
// unanswered, and the reader asks again on its own connection. A refusal of the connection's inbox ends
// the reading, since no answer to any request can come back.
func ask[T any](ctx context.Context, r *Reader, request func(context.Context) (T, error), again func(context.Context, *nats.Conn) (T, error)) (T, error) {
	conn := r.js.Conn()
	before := conn.LastError()
	answer, err := unanswered.Ask(ctx, r.js.Options().DefaultTimeout, request)
	if !unanswered.Is(err) {
		return answer, err
	}
	last := conn.LastError()
	if last == before || !errors.Is(last, nats.ErrPermissionViolation) {
		return answer, err
	}
	if r.inboxRefused(last) {
		return answer, last
	}
	if r.dial == nil {
		return answer, err
	}
	definiteCtx, cancel := context.WithTimeout(ctx, r.js.Options().DefaultTimeout)
	defer cancel()
	definite, definiteErr := bus.DefiniteOn(definiteCtx, r.dial, again)
	if definiteErr == nil || errors.Is(definiteErr, bus.ErrPublishDenied) {
		return definite, definiteErr
	}
	return answer, err
}

// missingRight is the refusal of the reader's pull, or of the connection's inbox, that came in since
// before. The pull's subject names the reader's own consumer, which no other sender pulls from, and
// each earlier pull of it was answered, since a batch that ends in an error leaves the consumer: so a
// refusal of that subject is the reader's own.
func (r *Reader) missingRight(before error, subject string) error {
	last := r.js.Conn().LastError()
	if last == before || !errors.Is(last, nats.ErrPermissionViolation) {
		return nil
	}
	if refused, sent := bus.RefusedPublishSubject(last); sent && refused == subject || r.inboxRefused(last) {
		return last
	}
	return nil
}

func (r *Reader) inboxRefused(last error) bool {
	inbox := strings.TrimSuffix(r.js.Conn().Opts.InboxPrefix, ".")
	if inbox == "" {
		inbox = strings.TrimSuffix(nats.InboxPrefix, ".")
	}
	return strings.Contains(last.Error(), `Subscription to "`+inbox)
}

func (r *Reader) apiPrefix() string {
	opts := r.js.Options()
	prefix := strings.TrimSuffix(opts.APIPrefix, ".")
	if prefix == "" {
		prefix = "$JS.API"
		if opts.Domain != "" {
			prefix = "$JS." + opts.Domain + ".API"
		}
	}
	return prefix
}

func (r *Reader) api(request string) string {
	return r.apiPrefix() + "." + request
}

// jetStreamOn is the reader's JetStream API on conn, a connection of a definite answer.
func (r *Reader) jetStreamOn(conn *nats.Conn) (jetstream.JetStream, error) {
	return jetstream.NewWithAPIPrefix(conn, r.apiPrefix())
}

// createConsumer makes the reader's consumer. A making that went unanswered on the reader's connection
// and was then made on a connection of its own (ask) keeps its name, so the next making asks for the
// same consumer on the reader's connection, and the server answers with the one it made.
func (r *Reader) createConsumer(ctx context.Context) error {
	if r.naming == "" {
		r.naming = nuid.Next()
	}
	name := r.naming
	config := jetstream.ConsumerConfig{
		Name:          name,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: r.next,
		AckPolicy: jetstream.AckNonePolicy, ReplayPolicy: jetstream.ReplayInstantPolicy,
		Replicas: 1, MemoryStorage: true, InactiveThreshold: 5 * time.Minute,
		MaxWaiting: 1, MaxRequestBatch: r.window,
	}
	var madeAside atomic.Bool
	handle, err := ask(ctx, r, func(ctx context.Context) (jetstream.Consumer, error) {
		return r.js.CreateConsumer(ctx, r.stream, config)
	}, func(ctx context.Context, conn *nats.Conn) (jetstream.Consumer, error) {
		js, err := r.jetStreamOn(conn)
		if err != nil {
			return nil, err
		}
		if _, err := js.CreateConsumer(ctx, r.stream, config); err != nil {
			return nil, err
		}
		madeAside.Store(true)
		return nil, errMadeAside
	})
	if err == nil || !madeAside.Load() {
		r.naming = ""
	}
	if err != nil {
		return err
	}
	if made := handle.CachedInfo(); made.Stream != r.stream || made.Name != name {
		return fmt.Errorf("%w: the making of consumer %s of %s was answered with %s of %s", bus.ErrOtherAnswer, name, r.stream, made.Name, made.Stream)
	}
	r.handle, r.consumer = handle, name
	r.deliverySeq = 0
	return nil
}

func (r *Reader) endBatch() {
	if r.batchCancel != nil {
		r.batchCancel()
		r.batchCancel = nil
	}
	r.batch, r.messages = nil, nil
}

func (r *Reader) leaveConsumer() {
	r.endBatch()
	r.handle = nil
	conn := r.js.Conn()
	_ = conn.PublishRequest(r.api("CONSUMER.DELETE."+r.stream+"."+r.consumer), conn.NewInbox(), nil)
}

type storedMessage struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Header   []byte    `json:"hdrs"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

func (r *Reader) raw(ctx context.Context, seq uint64) (*storedMessage, error) {
	body := append(strconv.AppendUint([]byte(`{"seq":`), seq, 10), '}')
	subject := r.api("STREAM.MSG.GET." + r.stream)
	reply, err := ask(ctx, r, func(ctx context.Context) (*nats.Msg, error) {
		return r.js.Conn().RequestWithContext(ctx, subject, body)
	}, func(ctx context.Context, conn *nats.Conn) (*nats.Msg, error) {
		return bus.AskDefinitely(ctx, conn, &nats.Msg{Subject: subject, Data: body})
	})
	if err != nil {
		return nil, err
	}
	var response struct {
		Message *storedMessage      `json:"message"`
		Error   *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return nil, err
	}
	if response.Error != nil {
		switch {
		case bus.LeaderReturnedNoMessage(response.Error):
			return nil, nats.ErrMsgNotFound
		case response.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound:
			return nil, jetstream.ErrStreamNotFound
		}
		return nil, response.Error
	}
	if response.Message == nil {
		return nil, jetstream.ErrInvalidJetStreamResponse
	}
	if response.Message.Header == nil {
		response.Message.Header = []byte{}
	}
	if response.Message.Sequence != seq {
		return nil, fmt.Errorf("%w: the read of message %d was answered with message %d", bus.ErrOtherAnswer, seq, response.Message.Sequence)
	}
	return response.Message, nil
}
