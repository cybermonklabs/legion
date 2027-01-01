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

// WithDial lets a refusal end the reading: each request that goes unanswered on the reader's connection
// goes out again on a connection of its own that dial opens (bus.DefiniteOn), and so does a probe of a
// pull whose heartbeat is missing. The first send of a request then waits at most half of the time that
// its caller has left, so the second keeps time. Without it the reader asks again on its own connection
// alone, and no refusal ends the reading.
func WithDial(dial bus.DefiniteDial) Option {
	return func(o *options) error { o.dial = dial; return nil }
}

// Info is the leader's log identity, settings, bounds and clock at one read.
type Info struct {
	LogID       string
	First, Last uint64
	At          time.Time
	Config      jetstream.StreamConfig
}

// Open owns an ephemeral reading from from, inclusive; CheckSettings is separate. It refuses a stream
// name that the JetStream client refuses before it sends anything. Where it fails after a create of the
// reader's consumer that may have made it, it sends the delete of that consumer, whatever ctx holds, and
// waits for the delete's answer only while ctx lasts.
func Open(ctx context.Context, js jetstream.JetStream, stream string, from uint64, opts ...Option) (*Reader, error) {
	if from == 0 {
		return nil, errors.New("log read start must be greater than zero")
	}
	if stream == "" {
		return nil, jetstream.ErrStreamNameRequired
	}
	if strings.ContainsAny(stream, ">*. /\\\t\r\n") {
		return nil, fmt.Errorf("%w: %q", jetstream.ErrInvalidStreamName, stream)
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
		if r.naming != "" {
			if deleteErr := r.deleteConsumer(ctx, r.naming); deleteErr != nil {
				err = errors.Join(err, fmt.Errorf("delete consumer %s of %s: %w", r.naming, r.stream, deleteErr))
			}
		}
		return nil, err
	}
	return r, nil
}

// Next returns only in-order deliveries of this reader's consumer. Of all errors only the few that no
// further request can mend end it: after each other one it reads on, for as long as ctx lives.
func (r *Reader) Next(ctx context.Context) (route.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer context.AfterFunc(r.ctx, stop)()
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
				if errors.Is(err, jetstream.ErrNoHeartbeat) {
					if refused := r.probe(ctx); refused != nil {
						err = refused
					}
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
		switch {
		case r.handle != nil:
			r.closeErr = r.deleteConsumer(context.Background(), r.consumer)
		case r.naming != "":
			r.closeErr = r.deleteConsumer(context.Background(), r.naming)
		}
	})
	return r.closeErr
}

func (r *Reader) deleteConsumer(ctx context.Context, name string) error {
	conn := r.js.Conn()
	reply := conn.NewInbox()
	if !conn.Opts.UseOldRequestStyle {
		reply += "." + nuid.Next()
	}
	replies, err := conn.SubscribeSync(reply)
	if err != nil {
		return err
	}
	defer func() { _ = replies.Unsubscribe() }()
	if err := conn.PublishRequest(r.api("CONSUMER.DELETE."+r.stream+"."+name), reply, nil); err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, r.js.Options().DefaultTimeout)
	defer cancel()
	answer, err := replies.NextMsgWithContext(wait)
	switch {
	case ctx.Err() != nil:
		return nil
	case err != nil:
		return err
	}
	return consumerDeleted(answer)
}

// Info reads the log's identity, bounds and settings at its leader.
func (r *Reader) Info(ctx context.Context) (Info, error) {
	return ask(ctx, r, func(ctx context.Context) (Info, error) {
		stream, err := r.js.Stream(ctx, r.stream)
		if err != nil {
			return Info{}, err
		}
		return r.infoOf(stream.CachedInfo())
	}, bus.AskDefinitely, r.api("STREAM.INFO."+r.stream), nil, func(reply *nats.Msg) (Info, error) {
		var response struct {
			Error *jetstream.APIError `json:"error"`
			*jetstream.StreamInfo
		}
		if err := json.Unmarshal(reply.Data, &response); err != nil {
			return Info{}, err
		}
		if response.Error != nil {
			if response.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound {
				return Info{}, jetstream.ErrStreamNotFound
			}
			return Info{}, response.Error
		}
		if response.StreamInfo == nil {
			return Info{}, jetstream.ErrInvalidJetStreamResponse
		}
		return r.infoOf(response.StreamInfo)
	})
}

func (r *Reader) infoOf(info *jetstream.StreamInfo) (Info, error) {
	if err := bus.RefuseOtherStream(r.stream, info.Config.Name); err != nil {
		return Info{}, err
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
	m := route.Message{LogID: r.logID, Seq: raw.Sequence, StoredAt: raw.Time.UnixNano(), Subject: raw.Subject, Header: header, Data: raw.Data}
	if copyrules.OnEnvoyLane(m.Subject) {
		m.HeaderBlock = raw.Header
	}
	return m, nil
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

func ask[T any](ctx context.Context, r *Reader, request func(context.Context) (T, error), again func(context.Context, *nats.Conn, *nats.Msg) (*nats.Msg, error), subject string, data []byte, parse func(*nats.Msg) (T, error)) (T, error) {
	limit := r.js.Options().DefaultTimeout
	if deadline, ok := ctx.Deadline(); ok && r.dial != nil {
		limit = min(limit, time.Until(deadline)/2)
	}
	answer, err := unanswered.Ask(ctx, limit, func(ctx context.Context) (T, error) {
		value, _, err := bus.Bounded(ctx, nil, func() (T, error) { return request(ctx) })
		return value, err
	})
	if r.dial == nil || !unanswered.Is(err) {
		return answer, err
	}
	definiteCtx, cancel := r.ownWait(ctx)
	defer cancel()
	reply, definiteErr := bus.DefiniteOn(definiteCtx, r.dial, func(ctx context.Context, conn *nats.Conn) (*nats.Msg, error) {
		return again(ctx, conn, &nats.Msg{Subject: subject, Data: data})
	})
	switch {
	case errors.Is(definiteErr, bus.ErrNoDefiniteAnswer):
		return answer, err
	case definiteErr != nil:
		var none T
		return none, definiteErr
	}
	return parse(reply)
}

func askFor[T any](ctx context.Context, r *Reader, subject string, data []byte, parse func(*nats.Msg) (T, error)) (T, error) {
	return ask(ctx, r, func(ctx context.Context) (T, error) {
		reply, err := r.js.Conn().RequestWithContext(ctx, subject, data)
		if err != nil {
			var none T
			return none, err
		}
		return parse(reply)
	}, bus.AskDefinitely, subject, data, parse)
}

func (r *Reader) probe(ctx context.Context) error {
	if r.dial == nil {
		return nil
	}
	probeCtx, cancel := r.ownWait(ctx)
	defer cancel()
	_, err := bus.DefiniteOn(probeCtx, r.dial, func(ctx context.Context, conn *nats.Conn) (*nats.Msg, error) {
		return bus.PullDefinitely(ctx, conn, &nats.Msg{Subject: r.api("CONSUMER.MSG.NEXT." + r.stream + "." + r.consumer), Data: fmt.Appendf(nil, `{"batch":%d,"no_wait":true}`, r.window+1)})
	})
	if errors.Is(err, nats.ErrPermissionViolation) && !errors.Is(err, bus.ErrNoDefiniteAnswer) {
		return err
	}
	return nil
}

func (r *Reader) ownWait(ctx context.Context) (context.Context, context.CancelFunc) {
	own, cancel := context.WithTimeout(ctx, r.js.Options().DefaultTimeout)
	if r.ctx == nil {
		return own, cancel
	}
	stop := context.AfterFunc(r.ctx, cancel)
	return own, func() {
		stop()
		cancel()
	}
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
	body, err := json.Marshal(struct {
		Stream string                   `json:"stream_name"`
		Config jetstream.ConsumerConfig `json:"config"`
		Action string                   `json:"action"`
	}{r.stream, config, "create"})
	if err != nil {
		return err
	}
	made := func(handle jetstream.Consumer, err error) (jetstream.Consumer, error) {
		if err != nil {
			return nil, err
		}
		if err := r.madeAs(handle.CachedInfo(), name); err != nil {
			return nil, err
		}
		return handle, nil
	}
	create := func(ctx context.Context) (jetstream.Consumer, error) {
		return made(r.js.CreateConsumer(ctx, r.stream, config))
	}
	handle, err := ask(ctx, r, create, bus.CreateDefinitely, r.api("CONSUMER.CREATE."+r.stream+"."+name), body, func(reply *nats.Msg) (jetstream.Consumer, error) {
		info, err := consumerMade(reply)
		if err != nil {
			return nil, err
		}
		return nil, r.madeAs(info, name)
	})
	if err == nil && handle == nil {
		handle, err = ask(ctx, r, func(ctx context.Context) (jetstream.Consumer, error) {
			return made(r.js.Consumer(ctx, r.stream, name))
		}, bus.AskDefinitely, r.api("CONSUMER.INFO."+r.stream+"."+name), nil, func(reply *nats.Msg) (jetstream.Consumer, error) {
			info, err := consumerMade(reply)
			if err != nil {
				return nil, err
			}
			if err := r.madeAs(info, name); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%w: the lookup of consumer %s of %s was answered only on a connection of its own", unanswered.ErrLimit, name, r.stream)
		})
	}
	if err == nil {
		r.naming = ""
	}
	if err != nil {
		return err
	}
	r.handle, r.consumer = handle, name
	r.deliverySeq = 0
	return nil
}

func (r *Reader) madeAs(made *jetstream.ConsumerInfo, name string) error {
	if made.Stream != r.stream || made.Name != name {
		return fmt.Errorf("%w: the making of consumer %s of %s was answered with %s of %s", bus.ErrOtherAnswer, name, r.stream, made.Name, made.Stream)
	}
	return nil
}

func consumerDeleted(reply *nats.Msg) error {
	if reply.Header.Get("Status") == "503" {
		return nats.ErrNoResponders
	}
	var response struct {
		Error   *jetstream.APIError `json:"error"`
		Success bool                `json:"success"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return err
	}
	switch {
	case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeConsumerNotFound:
		return nil
	case response.Error != nil:
		return response.Error
	case !response.Success:
		return jetstream.ErrInvalidJetStreamResponse
	}
	return nil
}

func consumerMade(reply *nats.Msg) (*jetstream.ConsumerInfo, error) {
	var response struct {
		Error *jetstream.APIError `json:"error"`
		*jetstream.ConsumerInfo
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return nil, err
	}
	if response.Error != nil {
		switch response.Error.ErrorCode {
		case jetstream.JSErrCodeStreamNotFound:
			return nil, jetstream.ErrStreamNotFound
		case jetstream.JSErrCodeConsumerNotFound:
			return nil, jetstream.ErrConsumerNotFound
		case jetstream.JSErrCodeMaximumConsumersLimit:
			return nil, jetstream.ErrMaximumConsumersLimit
		}
		return nil, response.Error
	}
	if response.ConsumerInfo == nil {
		return nil, jetstream.ErrConsumerCreationResponseEmpty
	}
	return response.ConsumerInfo, nil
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
	return askFor(ctx, r, r.api("STREAM.MSG.GET."+r.stream), body, func(reply *nats.Msg) (*storedMessage, error) {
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
	})
}
