package logread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/fanout/route"
)

// ErrClosed means the reader has been closed.
var ErrClosed = errors.New("log reader closed")

// DefaultWindow bounds the messages read ahead of Next.
const DefaultWindow = 10000

const (
	pullBatchMessages = 1000
	pullBatchBytes    = 4 << 20
)

// Option configures a reader's look-ahead window.
type Option func(*options) error

type options struct{ window int }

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
	r := &Reader{js: js, stream: stream, next: from, window: cfg.window}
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

// Next returns only in-order deliveries of this reader's consumer.
func (r *Reader) Next(ctx context.Context) (route.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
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
				if err != nil {
					return route.Message{}, err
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
		}
		if r.batch == nil {
			fetchCtx, cancel := context.WithCancel(r.ctx)
			batch, err := r.handle.Fetch(min(r.window, pullBatchMessages), jetstream.FetchContext(fetchCtx), jetstream.FetchHeartbeat(time.Second), jetstream.FetchMaxBytes(pullBatchBytes))
			if err != nil {
				cancel()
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
				if replaceConsumer(err) {
					if err := r.resetConsumer(ctx); err != nil {
						return route.Message{}, err
					}
					continue
				}
				if err != nil {
					return route.Message{}, err
				}
				continue
			}
			m, accepted, err := r.accept(delivered)
			if errors.Is(err, errDeliveryOrder) {
				if err := r.resetConsumer(ctx); err != nil {
					return route.Message{}, err
				}
				continue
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
	stream, err := r.js.Stream(ctx, r.stream)
	if err != nil {
		return Info{}, err
	}
	info := stream.CachedInfo()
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
			return route.Message{}, err
		}
	}
	m := route.Message{LogID: r.logID, Seq: raw.Sequence, StoredAt: raw.Time.UnixNano(), Subject: raw.Subject, Header: header, Data: raw.Data}
	if copyrules.OnEnvoyLane(m.Subject) {
		m.HeaderBlock = raw.Header
	}
	return m, nil
}

var errDeliveryOrder = errors.New("delivery out of order")

func replaceConsumer(err error) bool {
	return errors.Is(err, jetstream.ErrNoHeartbeat) ||
		errors.Is(err, jetstream.ErrConsumerDeleted) ||
		errors.Is(err, jetstream.ErrConsumerNotFound) ||
		errors.Is(err, jetstream.ErrConsumerLeadershipChanged) ||
		errors.Is(err, nats.ErrNoResponders) ||
		errors.Is(err, errDeliveryOrder)
}

func (r *Reader) createConsumer(ctx context.Context) error {
	handle, err := r.js.CreateConsumer(ctx, r.stream, jetstream.ConsumerConfig{
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: r.next,
		AckPolicy: jetstream.AckNonePolicy, ReplayPolicy: jetstream.ReplayInstantPolicy,
		Replicas: 1, MemoryStorage: true, InactiveThreshold: 5 * time.Minute,
		MaxWaiting: 1, MaxRequestBatch: r.window,
	})
	if err != nil {
		return err
	}
	r.handle, r.consumer = handle, handle.CachedInfo().Name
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

func (r *Reader) resetConsumer(ctx context.Context) error {
	r.endBatch()
	r.handle = nil
	if err := r.js.DeleteConsumer(ctx, r.stream, r.consumer); err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		return err
	}
	return r.createConsumer(ctx)
}

type storedMessage struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Header   []byte    `json:"hdrs"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

func (r *Reader) raw(ctx context.Context, seq uint64) (*storedMessage, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.js.Options().DefaultTimeout)
		defer cancel()
	}
	opts := r.js.Options()
	prefix := strings.TrimSuffix(opts.APIPrefix, ".")
	if prefix == "" {
		prefix = "$JS.API"
		if opts.Domain != "" {
			prefix = "$JS." + opts.Domain + ".API"
		}
	}
	request := append(strconv.AppendUint([]byte(`{"seq":`), seq, 10), '}')
	reply, err := r.js.Conn().RequestWithContext(ctx, prefix+".STREAM.MSG.GET."+r.stream, request)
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
		if response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return nil, nats.ErrMsgNotFound
		}
		return nil, response.Error
	}
	if response.Message == nil {
		return nil, jetstream.ErrInvalidJetStreamResponse
	}
	if response.Message.Header == nil {
		response.Message.Header = []byte{}
	}
	return response.Message, nil
}
