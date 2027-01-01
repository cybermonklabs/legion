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
	naming                  string
	durable, placed         bool
	next, deliverySeq       uint64
	passed, jumpedAt        uint64
	js                      jetstream.JetStream
	dial                    bus.DefiniteDial
	window                  int
	pull                    *pull
	pending                 route.Message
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
	if err != nil || meta.Stream != r.stream || meta.Consumer != r.consumer || meta.NumDelivered != 1 {
		r.dropped.Add(1)
		return route.Message{}, false, nil
	}
	if meta.Sequence.Stream < r.next || meta.Sequence.Consumer <= r.deliverySeq {
		r.dropped.Add(1)
		if r.durable {
			return route.Message{}, false, ErrSetBack
		}
		return route.Message{}, false, nil
	}
	if r.durable && r.jumps(meta.Sequence.Stream) || !r.durable && meta.Sequence.Consumer != r.deliverySeq+1 {
		r.dropped.Add(1)
		return route.Message{}, false, errDeliveryOrder
	}
	r.deliverySeq = meta.Sequence.Consumer
	return withHeaderFacts(route.Message{
		LogID: r.logID, Seq: meta.Sequence.Stream, StoredAt: meta.Timestamp.UnixNano(),
		Subject: m.Subject(), Header: m.Headers(), Data: m.Data(),
	}), true, nil
}

func (r *Reader) jumps(seq uint64) bool {
	if seq <= r.next+uint64(r.pullSize()) || r.jumpedAt == r.next {
		return false
	}
	r.jumpedAt = r.next
	return true
}

// Dropped counts rejected deliveries.
func (r *Reader) Dropped() uint64 { return r.dropped.Load() }
