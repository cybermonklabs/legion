package logread

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
)

// Hole names an inclusive range for which the log's leader answered that no message stands. A leader gives
// that answer for a message that it cannot read as well, so the caller asks again before it counts a loss.
type Hole struct{ First, Last uint64 }

func (h *Hole) Error() string { return fmt.Sprintf("log hole: %d through %d", h.First, h.Last) }

// Reader owns one ordered reading of the log.
type Reader struct {
	stream, consumer, logID string
	naming                  string // the name of a consumer made aside (createConsumer)
	next, deliverySeq       uint64
	js                      jetstream.JetStream
	dial                    bus.DefiniteDial
	handle                  jetstream.Consumer
	window                  int
	batch                   jetstream.MessageBatch
	messages                <-chan jetstream.Msg
	pending                 route.Message
	batchCancel             context.CancelFunc
	beforePull              error
	wait                    unanswered.Wait
	terminal                error
	dropped                 atomic.Uint64
	ctx                     context.Context
	cancel                  context.CancelFunc
	mu                      sync.Mutex
	closeOnce               sync.Once
	closeErr                error
}

type delivered interface {
	Metadata() (*jetstream.MsgMetadata, error)
	Headers() nats.Header
	Data() []byte
	Subject() string
}

func (r *Reader) accept(m delivered) (route.Message, bool, error) {
	meta, err := m.Metadata()
	if err != nil || meta.Stream != r.stream || meta.Consumer != r.consumer ||
		meta.NumDelivered != 1 || meta.Sequence.Stream < r.next ||
		meta.Sequence.Consumer <= r.deliverySeq {
		r.dropped.Add(1)
		return route.Message{}, false, nil
	}
	if meta.Sequence.Consumer != r.deliverySeq+1 {
		r.dropped.Add(1)
		return route.Message{}, false, errDeliveryOrder
	}
	r.deliverySeq = meta.Sequence.Consumer
	return route.Message{
		LogID: r.logID, Seq: meta.Sequence.Stream, StoredAt: meta.Timestamp.UnixNano(),
		Subject: m.Subject(), Header: m.Headers(), Data: m.Data(),
	}, true, nil
}

// Dropped counts rejected deliveries.
func (r *Reader) Dropped() uint64 { return r.dropped.Load() }
