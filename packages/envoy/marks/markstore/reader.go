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

// Keys is one full reading: every key that the bucket holds for the owner. Unread counts those that the
// bucket holds and did not give, because another process of the owner took them, or because the server
// cannot read one: the reader stops there, and gives no key behind it either. Nobody knows which they
// are: where Unread is not 0, a key that is not in Keys is unknown, not missing.
type Keys struct {
	Keys   []Key
	Unread int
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
	keys, _, err := r.readAll(ctx, func() {})
	return keys, err
}

func (r *Reader) readAll(ctx context.Context, afterReset func()) (Keys, *jetstream.ConsumerInfo, error) {
	op := "read all keys of " + r.durable + " in " + r.stream
	failed := func(err error) (Keys, *jetstream.ConsumerInfo, error) { return Keys{}, nil, &Outage{Op: op, Err: err} }
	reset, err := r.js.ResetConsumerToSequence(ctx, r.stream, r.durable, 1)
	if err != nil {
		return failed(err)
	}
	afterReset()
	if r.consumer, err = r.js.Consumer(ctx, r.stream, r.durable); err != nil {
		return failed(err)
	}
	var keys Keys
	names := map[string]struct{}{}
	held := int(reset.NumPending)
	info := r.consumer.CachedInfo()
	for stopped := false; len(names) < held; {
		batch, err := r.consumer.FetchNoWait(readerBatch)
		if err != nil {
			return failed(err)
		}
		read, err := r.keysOf(batch)
		if err != nil {
			return failed(err)
		}
		for _, key := range read {
			names[key.Name] = struct{}{}
		}
		keys.Keys = append(keys.Keys, read...)
		if len(read) > 0 {
			stopped = false
			continue
		}
		if info, err = r.consumer.Info(ctx); err != nil {
			return failed(err)
		}
		if info.NumPending == 0 || stopped {
			break
		}
		stopped = true
	}
	keys.Unread = max(0, held-len(names))
	return keys, info, nil
}

// Next returns the changes since the last reading, and none where wait passes without one.
func (r *Reader) Next(wait time.Duration) ([]Key, error) {
	op := "read the changes of " + r.durable + " in " + r.stream
	if r.consumer == nil {
		return nil, &Refused{Op: op, Err: errors.New("ReadAll comes first")}
	}
	batch, err := r.consumer.Fetch(1, jetstream.FetchMaxWait(wait))
	if err != nil {
		return nil, &Outage{Op: op, Err: err}
	}
	keys, err := r.keysOf(batch)
	if err != nil {
		return nil, &Outage{Op: op, Err: err}
	}
	for more := keys; len(more) > 0; keys = append(keys, more...) {
		if batch, err = r.consumer.FetchNoWait(readerBatch); err != nil {
			return nil, &Outage{Op: op, Err: err}
		}
		if more, err = r.keysOf(batch); err != nil {
			return nil, &Outage{Op: op, Err: err}
		}
	}
	return keys, nil
}

func (r *Reader) keysOf(batch jetstream.MessageBatch) ([]Key, error) {
	var keys []Key
	for msg := range batch.Messages() {
		meta, err := msg.Metadata()
		if err != nil {
			return nil, err
		}
		key := Key{Name: strings.TrimPrefix(msg.Subject(), r.prefix), Value: Value{Revision: meta.Sequence.Stream}}
		if !bus.IsKeyMarker(msg.Headers()) {
			key.Data = append([]byte{}, msg.Data()...)
		}
		keys = append(keys, key)
	}
	return keys, batch.Error()
}
