package markstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

const readerBatch = 256

// Reader reads the keys of one owner in one bucket through the owner's fixed reader there
// (topology.OwnerReaders). An owner reads fan-out's answers and the role service's each through one, and
// its marks through Owner. One goroutine uses a Reader.
type Reader struct {
	js              jetstream.JetStream
	stream, durable string
	prefix          string
	consumer        jetstream.Consumer
}

// Key is one key of a bucket with its value. A deleted key has no Data.
type Key struct {
	Name string
	Value
}

// Keys is one full reading: every key that the bucket holds for the owner. A key that was written
// meanwhile can come two times, the newer value last.
//
// Unread counts the values that did not come, because the reader stops at one that the server cannot
// read. Nobody knows which they are: where Unread is not 0, a key that is not in Keys is unknown, not
// missing.
//
// IsShared says that another process of the owner took a value from the reader or set it back meanwhile,
// as at a deploy. The reader numbers each delivery, and one is missing or comes again. What came counts,
// but a key that is not in Keys is neither missing nor unknown for that: the owner reads again.
type Keys struct {
	Keys     []Key
	Unread   int
	IsShared bool
}

// NewReader returns the reader of owner in bucket over conn.
func NewReader(conn *nats.Conn, bucket, owner string) (*Reader, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, fmt.Errorf("markstore: %w", err)
	}
	return &Reader{js: js, stream: "KV_" + bucket, durable: topology.OwnerReaderName(owner), prefix: "$KV." + bucket + "."}, nil
}

// ReadAll sets the reader back to the first message and reads every key. An owner calls it when it
// starts and in each of its passes. So it finds a change that a broken reader or another process kept
// from it, and a key that the servers lost without a word. An error is a reading that did not come to
// its end, and says nothing about any key.
func (r *Reader) ReadAll(ctx context.Context) (Keys, error) {
	keys, _, err := r.readAll(ctx, func(int) {})
	return keys, err
}

func (r *Reader) readAll(ctx context.Context, beforeFetch func(number int)) (Keys, *jetstream.ConsumerInfo, error) {
	op := "read all keys of " + r.durable + " in " + r.stream
	failed := func(err error) (Keys, *jetstream.ConsumerInfo, error) { return Keys{}, nil, &Outage{Op: op, Err: err} }
	if _, err := r.js.ResetConsumerToSequence(ctx, r.stream, r.durable, 1); err != nil {
		return failed(err)
	}
	var err error
	if r.consumer, err = r.js.Consumer(ctx, r.stream, r.durable); err != nil {
		return failed(err)
	}
	var keys Keys
	var info *jetstream.ConsumerInfo
	last := uint64(0)
	for number, stopped := 0, false; ; number++ {
		beforeFetch(number)
		batch, err := r.consumer.FetchNoWait(readerBatch)
		if err != nil {
			return failed(err)
		}
		read, deliveries, err := r.keysOf(batch)
		if err != nil {
			return failed(err)
		}
		for _, delivery := range deliveries {
			keys.IsShared = keys.IsShared || delivery != last+1
			last = delivery
		}
		keys.Keys = append(keys.Keys, read...)
		if len(read) == readerBatch {
			stopped = false
			continue
		}
		if info, err = r.consumer.Info(ctx); err != nil {
			return failed(err)
		}
		if info.NumPending == 0 || stopped && len(read) == 0 {
			break
		}
		stopped = len(read) == 0
	}
	if keys.IsShared = keys.IsShared || info.Delivered.Consumer != last; !keys.IsShared {
		keys.Unread = int(info.NumPending)
	}
	return keys, info, nil
}

// Next returns the changes since the last reading, and none where wait passes without one. A change that
// another process took, or that an error swallowed, comes with the next full reading.
func (r *Reader) Next(wait time.Duration) ([]Key, error) {
	op := "read the changes of " + r.durable + " in " + r.stream
	if r.consumer == nil {
		return nil, &Refused{Op: op, Err: errors.New("ReadAll comes first")}
	}
	batch, err := r.consumer.Fetch(1, jetstream.FetchMaxWait(wait))
	if err != nil {
		return nil, &Outage{Op: op, Err: err}
	}
	keys, _, err := r.keysOf(batch)
	if err != nil {
		return nil, &Outage{Op: op, Err: err}
	}
	for more := keys; len(more) > 0; keys = append(keys, more...) {
		if batch, err = r.consumer.FetchNoWait(readerBatch); err != nil {
			return nil, &Outage{Op: op, Err: err}
		}
		if more, _, err = r.keysOf(batch); err != nil {
			return nil, &Outage{Op: op, Err: err}
		}
	}
	return keys, nil
}

func (r *Reader) keysOf(batch jetstream.MessageBatch) (keys []Key, deliveries []uint64, err error) {
	for msg := range batch.Messages() {
		meta, err := msg.Metadata()
		if err != nil {
			return nil, nil, err
		}
		deliveries = append(deliveries, meta.Sequence.Consumer)
		key := Key{Name: strings.TrimPrefix(msg.Subject(), r.prefix), Value: Value{Revision: meta.Sequence.Stream}}
		if !bus.IsKeyMarker(msg.Headers()) {
			key.Data = append([]byte{}, msg.Data()...)
		}
		keys = append(keys, key)
	}
	return keys, deliveries, batch.Error()
}
