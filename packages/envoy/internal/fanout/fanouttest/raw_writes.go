package fanouttest

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// RawWrite is one ordered-consumer delivery, without decoded-value or body deduplication.
// StreamSequence comes from JetStream metadata, not a timestamp or a witness header.
type RawWrite struct {
	Stream           string        `json:"stream"`
	Subject          string        `json:"subject"`
	StreamSequence   uint64        `json:"stream_sequence"`
	Consumer         string        `json:"consumer"`
	ConsumerSequence uint64        `json:"consumer_sequence"`
	StoredAt         time.Time     `json:"stored_at"`
	Header           natsgo.Header `json:"header"`
	Data             []byte        `json:"body_base64"`
}

// RawWrites retains raw ordered-consumer deliveries, including byte-identical successive values.
// A history-one stream can replace a batch member before delivery; the paired batch acknowledgement
// and the complete client publications are needed to account for such members.
type RawWrites struct {
	mu      sync.Mutex
	writes  []RawWrite
	err     error
	closed  bool
	consume jetstream.ConsumeContext
}

// WatchRawWrites starts at the stream's current tail and keeps every delivery of filters.
func WatchRawWrites(ctx context.Context, js jetstream.JetStream, stream string, filters ...string) (*RawWrites, error) {
	consumer, err := js.OrderedConsumer(ctx, stream, jetstream.OrderedConsumerConfig{FilterSubjects: filters, DeliverPolicy: jetstream.DeliverNewPolicy})
	if err != nil {
		return nil, err
	}
	watch := &RawWrites{}
	watch.consume, err = consumer.Consume(func(msg jetstream.Msg) {
		meta, err := msg.Metadata()
		watch.mu.Lock()
		defer watch.mu.Unlock()
		if watch.closed {
			return
		}
		if err != nil {
			watch.err = err
			return
		}
		header := maps.Clone(msg.Headers())
		for key, values := range header {
			header[key] = slices.Clone(values)
		}
		watch.writes = append(watch.writes, RawWrite{Stream: meta.Stream, Subject: msg.Subject(), StreamSequence: meta.Sequence.Stream, Consumer: meta.Consumer, ConsumerSequence: meta.Sequence.Consumer, StoredAt: meta.Timestamp, Header: header, Data: bytes.Clone(msg.Data())})
	})
	if err != nil {
		return nil, err
	}
	return watch, nil
}

// Stop stops this watch's delivery callback.
func (w *RawWrites) Stop() { w.consume.Stop() }

// Seen returns deliveries in consumer order and any metadata error. Identical bodies remain separate.
func (w *RawWrites) Seen() ([]RawWrite, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.writes), w.err
}

// RawWriteSnapshot is the final set of callbacks retained before ClosedAt under the watch lock.
// It is an observation boundary, not proof that the consumer delivered every retained write.
type RawWriteSnapshot struct {
	ClosedAt time.Time  `json:"closed_at"`
	Writes   []RawWrite `json:"deliveries"`
}

// Finish closes the observation; later callbacks cannot enter its snapshot. Stop ends delivery.
func (w *RawWrites) Finish() (RawWriteSnapshot, error) {
	w.mu.Lock()
	w.closed = true
	snapshot, err := RawWriteSnapshot{ClosedAt: time.Now(), Writes: slices.Clone(w.writes)}, w.err
	w.mu.Unlock()
	return snapshot, err
}
