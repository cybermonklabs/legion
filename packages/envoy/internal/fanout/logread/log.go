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

// ErrSetBack ends a reading of a durable that another reading has set back. The caller opens the
// durable again only while its own claim stands, since that ends the other reading in turn.
var ErrSetBack = errors.New("log reader set back by another reading")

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

// Info is the leader's log identity, settings, bounds, clock and lead at one read.
type Info struct {
	LogID       string
	First, Last uint64
	At          time.Time
	Config      jetstream.StreamConfig
	Lead        Lead
}

// Lead is one lead of a stream: the server that leads it and since when, in nanoseconds since 1970, so a
// server that lost the lead and took it back has another one. A stream with one copy names no time.
type Lead struct {
	Server string
	Since  int64
}

// ReadInfo reads a stream's Info without a reader.
func ReadInfo(ctx context.Context, js jetstream.JetStream, stream string) (Info, error) {
	return named(stream)(unanswered.Ask(ctx, js.Options().DefaultTimeout, stateOf(js, stream)))
}

// AwaitInfo is ReadInfo for a slice's start, which can come before the store has its new leader: it asks again each
// second within the time of one request.
func AwaitInfo(ctx context.Context, js jetstream.JetStream, stream string) (Info, error) {
	return named(stream)(unanswered.Read(ctx, js.Options().DefaultTimeout, stateOf(js, stream)))
}

func stateOf(js jetstream.JetStream, stream string) func(context.Context) (Info, error) {
	return func(ctx context.Context) (Info, error) {
		handle, err := js.Stream(ctx, stream)
		if err != nil {
			return Info{}, err
		}
		return InfoOf(handle.CachedInfo(), stream)
	}
}

func named(stream string) func(Info, error) (Info, error) {
	return func(info Info, err error) (Info, error) {
		if err != nil {
			err = fmt.Errorf("read the state of %s: %w", stream, err)
		}
		return info, err
	}
}

// InfoOf takes an answer about stream only where the stream's leader gave it: a server that has just started
// can answer with a count of nothing.
func InfoOf(answer *jetstream.StreamInfo, stream string) (Info, error) {
	if err := bus.RefuseOtherStream(stream, answer.Config.Name); err != nil {
		return Info{}, err
	}
	if err := bus.AnsweredByLeader(answer.Cluster, answer.Config.Replicas); err != nil {
		return Info{}, fmt.Errorf("the state of stream %s: %w", stream, err)
	}
	id := answer.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" {
		return Info{}, fmt.Errorf("log %s has no %s identity", stream, bus.StreamIDMetadataKey)
	}
	info := Info{
		LogID: id, First: answer.State.FirstSeq, Last: answer.State.LastSeq,
		At: answer.TimeStamp, Config: answer.Config, Lead: Lead{Server: answer.Cluster.Leader},
	}
	if since := answer.Cluster.LeaderSince; since != nil {
		info.Lead.Since = since.UnixNano()
	}
	return info, nil
}

// Open owns an ephemeral reading from from, inclusive; CheckSettings is separate.
func Open(ctx context.Context, js jetstream.JetStream, stream string, from uint64, opts ...Option) (*Reader, error) {
	return open(ctx, &Reader{js: js, stream: stream, next: from}, opts)
}

// OpenDurable sets the provisioned consumer durable back to from, inclusive, and reads on from there. It
// refuses a start above the number that the log stores next. A start below the log's first number gives
// a Hole from Next.
func OpenDurable(ctx context.Context, js jetstream.JetStream, stream, durable string, from uint64, opts ...Option) (*Reader, error) {
	if durable == "" {
		return nil, errors.New("log reader needs the name of its durable")
	}
	return open(ctx, &Reader{js: js, stream: stream, consumer: durable, durable: true, next: from}, opts)
}

func open(ctx context.Context, r *Reader, opts []Option) (*Reader, error) {
	if r.next == 0 {
		return nil, errors.New("log read start must be greater than zero")
	}
	cfg := options{window: DefaultWindow}
	for _, opt := range opts {
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	r.window, r.wait = cfg.window, unanswered.Wait{What: "log", Note: cfg.note}
	info, err := r.Info(ctx)
	if err != nil {
		return nil, err
	}
	if r.durable && r.next > info.Last+1 {
		return nil, fmt.Errorf("log read start %d is above the log's next number %d", r.next, info.Last+1)
	}
	r.logID = info.LogID
	r.ctx, r.cancel = context.WithCancel(context.Background())
	if err := r.place(ctx); err != nil {
		r.cancel()
		return nil, err
	}
	return r, nil
}

// Next returns the messages in order, without a gap, from the reader's start on. Of all errors only
// ErrSetBack, a Hole and the few that no further request can mend end the reading: after each other one it
// reads on, for as long as ctx lives.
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
		if r.next <= r.passed {
			m, err := r.Get(ctx, r.next)
			if errors.Is(err, nats.ErrMsgNotFound) {
				if err := r.missing(ctx); err != nil {
					return route.Message{}, err
				}
				continue
			}
			if err != nil {
				return route.Message{}, err
			}
			r.next++
			return m, nil
		}
		if r.pending.Seq != 0 {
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
		if !r.placed {
			if err := r.place(ctx); err != nil {
				return route.Message{}, err
			}
			r.note(unanswered.Note{Kind: unanswered.Restarted, At: time.Now()})
		}
		if r.pull == nil {
			if err := r.startPull(); err != nil {
				r.leaveConsumer()
				return route.Message{}, err
			}
		}
		err := r.receive(ctx)
		switch {
		case err == nil:
			r.wait.End()
		case errors.Is(err, ErrSetBack):
			r.endBatch()
			r.terminal = err
		case ctx.Err() != nil || r.ctx.Err() != nil:
			return route.Message{}, err
		default:
			if refused := r.missingRight(r.beforePull, r.api("CONSUMER.MSG.NEXT."+r.stream+"."+r.consumer)); refused != nil {
				err = refused
			}
			r.leaveConsumer()
			return route.Message{}, err
		}
	}
}

func (r *Reader) missing(ctx context.Context) error {
	info, err := r.Info(ctx)
	if err != nil {
		return err
	}
	if info.Last < r.next {
		r.leaveConsumer()
		return nil
	}
	last := max(r.next, min(info.First-1, r.passed))
	for ; last < r.passed; last++ {
		if _, err := r.Get(ctx, last+1); err == nil {
			break
		} else if !errors.Is(err, nats.ErrMsgNotFound) {
			return err
		}
	}
	r.endBatch()
	r.terminal = &Hole{First: r.next, Last: last}
	return nil
}

// Close stops reading. It deletes the reader's consumer where the reader made it, and leaves a durable.
func (r *Reader) Close() error {
	r.closeOnce.Do(func() {
		r.cancel()
		r.mu.Lock()
		defer r.mu.Unlock()
		r.endBatch()
		r.pending = route.Message{}
		if r.placed && !r.durable {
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
	stream, err := ask(ctx, r, r.api("STREAM.INFO."+r.stream), func(ctx context.Context) (jetstream.Stream, error) { return r.js.Stream(ctx, r.stream) })
	if err != nil {
		return Info{}, err
	}
	return InfoOf(stream.CachedInfo(), r.stream)
}

// Get reads an exact log message at the leader, never with a direct get. It leaves a header that cannot be
// decoded empty, as the client does in a delivery, so a skipped message is the same message.
func (r *Reader) Get(ctx context.Context, seq uint64) (route.Message, error) {
	raw, err := r.raw(ctx, seq)
	if err != nil {
		return route.Message{}, err
	}
	var header nats.Header
	if len(raw.Header) != 0 {
		header, _ = nats.DecodeHeadersMsg(raw.Header)
	}
	m := withHeaderFacts(route.Message{LogID: r.logID, Seq: raw.Sequence, StoredAt: raw.Time.UnixNano(), Subject: raw.Subject, Header: header, Data: raw.Data})
	if copyrules.OnEnvoyLane(m.Subject) {
		m.HeaderBlock = raw.Header
	}
	return m, nil
}

func withHeaderFacts(m route.Message) route.Message {
	m.First, _ = bus.FirstSubject(m.Subject, m.Header)
	_, m.RoleCopy = m.Header[bus.RoleCopyHeader]
	return m
}

var (
	errDeliveryOrder  = errors.New("delivery out of order")
	errChangedMessage = errors.New("the log's leader holds another message under the number of a delivered one")
)

var endings = []error{jetstream.ErrStreamNotFound, nats.ErrPermissionViolation, nats.ErrConnectionClosed}

var interruptions = []error{
	jetstream.ErrNoHeartbeat, jetstream.ErrConsumerDeleted, jetstream.ErrConsumerNotFound, jetstream.ErrConsumerLeadershipChanged,
	jetstream.ErrServerShutdown, jetstream.ErrBatchCompleted, errDeliveryOrder,
}

func oneOf(err error, of []error) bool {
	return slices.ContainsFunc(of, func(one error) bool { return errors.Is(err, one) })
}

func ask[T any](ctx context.Context, r *Reader, subject string, request func(context.Context) (T, error)) (T, error) {
	before := r.js.Conn().LastError()
	answer, err := unanswered.Ask(ctx, r.js.Options().DefaultTimeout, request)
	if unanswered.Is(err) {
		if refused := r.missingRight(before, subject); refused != nil {
			err = refused
		}
	}
	return answer, err
}

func (r *Reader) missingRight(before error, subject string) error {
	conn := r.js.Conn()
	last := conn.LastError()
	if last == before || !errors.Is(last, nats.ErrPermissionViolation) {
		return nil
	}
	inbox := strings.TrimSuffix(conn.Opts.InboxPrefix, ".")
	if inbox == "" {
		inbox = strings.TrimSuffix(nats.InboxPrefix, ".")
	}
	if refused, sent := bus.RefusedPublishSubject(last); sent && strings.HasPrefix(refused, subject) || strings.Contains(last.Error(), `Subscription to "`+inbox) {
		return last
	}
	return nil
}

func (r *Reader) api(request string) string {
	opts := r.js.Options()
	prefix := strings.TrimSuffix(opts.APIPrefix, ".")
	if prefix == "" {
		prefix = "$JS.API"
		if opts.Domain != "" {
			prefix = "$JS." + opts.Domain + ".API"
		}
	}
	return prefix + "." + request
}

func (r *Reader) place(ctx context.Context) error {
	if r.durable {
		reset, err := ask(ctx, r, r.api("CONSUMER.RESET."+r.stream+"."+r.consumer), func(ctx context.Context) (*jetstream.ConsumerResetResponse, error) {
			return r.js.ResetConsumerToSequence(ctx, r.stream, r.consumer, r.next)
		})
		if err == nil && (reset.Stream != r.stream || reset.Name != r.consumer || reset.ResetSeq != r.next) {
			err = fmt.Errorf("%w: it sets back %s on %s to %d", bus.ErrOtherAnswer, reset.Name, reset.Stream, reset.ResetSeq)
		}
		if err != nil {
			return fmt.Errorf("set the log reader %s back to %d: %w", r.consumer, r.next, err)
		}
		r.placed, r.deliverySeq = true, 0
		return nil
	}
	name := nuid.Next()
	handle, err := ask(ctx, r, r.api("CONSUMER.CREATE."+r.stream+"."), func(ctx context.Context) (jetstream.Consumer, error) {
		return r.js.CreateConsumer(ctx, r.stream, jetstream.ConsumerConfig{
			Name:          name,
			DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: r.next,
			AckPolicy: jetstream.AckNonePolicy, ReplayPolicy: jetstream.ReplayInstantPolicy,
			Replicas: 1, MemoryStorage: true, InactiveThreshold: 5 * time.Minute,
			MaxWaiting: 1, MaxRequestBatch: r.window,
		})
	})
	if err != nil {
		return err
	}
	if made := handle.CachedInfo(); made.Stream != r.stream || made.Name != name {
		r.leave(name)
		return fmt.Errorf("%w: the making of consumer %s of %s was answered with %s of %s", bus.ErrOtherAnswer, name, r.stream, made.Name, made.Stream)
	}
	r.consumer, r.placed, r.deliverySeq = name, true, 0
	return nil
}

func (r *Reader) leaveConsumer() {
	r.endBatch()
	r.placed, r.passed, r.pending = false, 0, route.Message{}
	if !r.durable {
		r.leave(r.consumer)
	}
}

func (r *Reader) leave(consumer string) {
	conn := r.js.Conn()
	_ = conn.PublishRequest(r.api("CONSUMER.DELETE."+r.stream+"."+consumer), conn.NewInbox(), nil)
}

type storedMessage struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Header   []byte    `json:"hdrs"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

// StoredAt reads at the log's leader when it stored message seq. It needs no reader.
func StoredAt(ctx context.Context, js jetstream.JetStream, stream string, seq uint64) (time.Time, error) {
	raw, err := (&Reader{js: js, stream: stream}).raw(ctx, seq)
	if err != nil {
		return time.Time{}, err
	}
	return raw.Time, nil
}

// MessageAt reads message seq at the log's leader, as a Reader gives it. It needs no reader.
func MessageAt(ctx context.Context, js jetstream.JetStream, stream string, seq uint64) (route.Message, error) {
	m, err := (&Reader{js: js, stream: stream}).Get(ctx, seq)
	if err == nil && m.Seq != seq {
		return route.Message{}, fmt.Errorf("%w: the read of message %d gave message %d", bus.ErrOtherAnswer, seq, m.Seq)
	}
	return m, err
}

func (r *Reader) raw(ctx context.Context, seq uint64) (*storedMessage, error) {
	body := append(strconv.AppendUint([]byte(`{"seq":`), seq, 10), '}')
	subject := r.api("STREAM.MSG.GET." + r.stream)
	reply, err := ask(ctx, r, subject, func(ctx context.Context) (*nats.Msg, error) {
		return r.js.Conn().RequestWithContext(ctx, subject, body)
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
