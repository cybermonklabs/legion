package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The tail readers. Each owner reads envoy_presence and envoy_session_positions, which the
// sessions' libraries write, through one ordered consumer of each bucket's stream from the newest
// value of each key (jetstream.DeliverLastPerSubjectPolicy) and then each later write, and drops
// the keys of other partitions' sessions (native.FanoutPartition). A bucket's tail is what it held
// once the consumer existed: the values a reader reads at or below the stream's last sequence then,
// read from the stream's leader with its information.

// tailConsumer is an owner's ordered consumer of one bucket's stream, which ends when the owner
// stops or its reader stops it.
type tailConsumer struct {
	consume jetstream.ConsumeContext
	stop    chan struct{}
	once    sync.Once
}

// tailMessage is one value a tail consumer delivered: its key, its body, whether it deletes or
// purges its key, its stream sequence and stored time, whether it is a value of the bucket's tail
// (inTail), and whether the consumer has read the bucket to its tail with it (reachesTail).
type tailMessage struct {
	key         string
	data        []byte
	removes     bool
	seq         uint64
	storedAt    time.Time
	inTail      bool
	reachesTail bool
}

// consumeTail starts the owner's ordered consumer of bucket's stream from the newest value of each
// key, and hands each value it delivers to take, one at a time and in stream order. It reports
// whether the bucket held nothing when the consumer was made, its tail read already. A value is of
// the tail where its sequence is at or below the stream's last sequence read once the consumer
// existed, and it reaches the tail where its sequence is at or above that one, or where the
// consumer has nothing more pending after it.
func (o *Owner) consumeTail(ctx context.Context, bucket string, take func(tailMessage)) (*tailConsumer, bool, error) {
	if err := o.Err(); err != nil {
		return nil, false, err
	}
	stream, prefix := "KV_"+bucket, "$KV."+bucket+"."
	consumer, err := o.h.js.OrderedConsumer(ctx, stream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{prefix + ">"},
		DeliverPolicy:  jetstream.DeliverLastPerSubjectPolicy,
	})
	if err != nil {
		return nil, false, fmt.Errorf("store: read %s from the newest value of each key: %w", bucket, err)
	}
	state, err := streamState(ctx, o.h.js, stream)
	if err != nil {
		return nil, false, err
	}
	empty := consumer.CachedInfo().NumPending == 0
	consume, err := consumer.Consume(func(msg jetstream.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			o.log.Warn("a tail reader passed over a value with no metadata", "bucket", bucket, "subject", msg.Subject(), "error", err)
			return
		}
		take(tailMessage{
			key:         strings.TrimPrefix(msg.Subject(), prefix),
			data:        msg.Data(),
			removes:     msg.Headers().Get(kvOperationHeader) != "",
			seq:         meta.Sequence.Stream,
			storedAt:    meta.Timestamp,
			inTail:      meta.Sequence.Stream <= state.LastSeq,
			reachesTail: meta.Sequence.Stream >= state.LastSeq || meta.NumPending == 0,
		})
	}, jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
		o.log.Warn("a tail reader's consumer reported an error; it reads on from its last value", "bucket", bucket, "error", err)
	}))
	if err != nil {
		return nil, false, fmt.Errorf("store: read %s: %w", bucket, err)
	}
	c := &tailConsumer{consume: consume, stop: make(chan struct{})}
	go func() {
		select {
		case <-o.ctx.Done():
		case <-c.stop:
		}
		consume.Stop()
	}()
	return c, empty, nil
}

// end stops the consumer.
func (c *tailConsumer) end() { c.once.Do(func() { close(c.stop) }) }

// Presence is one presence record a presence reader read: its session and the time the bucket
// stored it, which the protocol core weighs absence by.
type Presence struct {
	Session string
	At      time.Time
}

// PresenceReader is an owner's reader of envoy_presence: each presence of a session of the
// owner's partition, the newest of each key first and each later write after. A record whose body
// is no presence of its key's session is passed over.
type PresenceReader struct {
	owner      *Owner
	partitions uint32
	consumer   *tailConsumer
	// tailed is closed once the reader has read the bucket to its tail.
	tailed     chan struct{}
	tailedOnce sync.Once

	mu   sync.Mutex
	read []Presence

	// applied is whether CheckAbsence has applied the tail to its core; the arm's one goroutine
	// alone reads and writes it.
	applied bool
}

// ReadPresence starts the owner's reader of envoy_presence for its partition of partitions.
func (o *Owner) ReadPresence(ctx context.Context, partitions uint32) (*PresenceReader, error) {
	if partitions == 0 || o.cfg.Partition >= partitions {
		return nil, fmt.Errorf("store: partition %d is no partition of %d", o.cfg.Partition, partitions)
	}
	r := &PresenceReader{owner: o, partitions: partitions, tailed: make(chan struct{})}
	consumer, empty, err := o.consumeTail(ctx, native.PresenceBucket, r.take)
	if err != nil {
		return nil, err
	}
	r.consumer = consumer
	if empty {
		r.tailedOnce.Do(func() { close(r.tailed) })
	}
	return r, nil
}

// take keeps m where it is a presence of a session of the reader's partition, and marks the tail
// read where m reaches it.
func (r *PresenceReader) take(m tailMessage) {
	if sid, _, ok := strings.Cut(m.key, "."); ok && !m.removes && native.FanoutPartition(sid, r.partitions) == r.owner.cfg.Partition {
		presence, err := native.DecodePresence(m.data)
		switch {
		case err != nil:
			r.owner.log.Warn("the presence reader passed over a value that is no presence", "key", m.key, "seq", m.seq, "error", err)
		case presence.SessionID != sid:
			r.owner.log.Warn("the presence reader passed over a presence of another session than its key's", "key", m.key, "seq", m.seq, "session", presence.SessionID)
		default:
			r.mu.Lock()
			r.read = append(r.read, Presence{Session: sid, At: m.storedAt})
			r.mu.Unlock()
		}
	}
	if m.reachesTail {
		r.tailedOnce.Do(func() { close(r.tailed) })
	}
}

// Stop stops the reader; the owner's stop stops it too.
func (r *PresenceReader) Stop() { r.consumer.end() }

// Apply applies to core each presence the reader read since the last Apply, in the order read
// (protocol.Partition.Presence).
func (r *PresenceReader) Apply(core *protocol.Partition) {
	r.mu.Lock()
	read := r.read
	r.read = nil
	r.mu.Unlock()
	for _, presence := range read {
		core.Presence(presence.Session, presence.At)
	}
}

// CheckAbsence is the owner's check of absence at now, the active-owner stream-time clock: the
// retirement records core owes then (protocol.Partition.Tick). Its first check waits until the
// reader has read envoy_presence to its tail, applies what it read to core and marks the tail read
// (protocol.Partition.PresenceTailRead), so no context's absence is weighed before its session's
// newest presence is. Each check applies every presence read since the last one first (Apply). The
// arm calls it from the one goroutine that runs core. A stopped owner checks nothing and answers
// its stop.
func (r *PresenceReader) CheckAbsence(ctx context.Context, core *protocol.Partition, now time.Time) ([]protocol.Write, error) {
	if !r.applied {
		select {
		case <-r.tailed:
		case <-r.owner.ctx.Done():
			return nil, r.owner.Err()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		r.Apply(core)
		core.PresenceTailRead()
		r.applied = true
	}
	if err := r.owner.Err(); err != nil {
		return nil, err
	}
	r.Apply(core)
	return core.Tick(now), nil
}

// PositionReader is an owner's reader of envoy_session_positions: each native context position of
// a session of the owner's partition, the newest of each key first and each later write after,
// which it counts into the receipt series. The values of the bucket's tail are each key's position
// the counts start from, and count nothing. Each later write is weighed against its key's position
// before it (none for a key the reader has not read yet):
//
//   - a write whose outcome is handled and that raises read_seq, mailbox_seq or both counts one
//     receipt (Receipts), a handled copy from another mailbox, which raises only read_seq and
//     source_seq, included, and one that raises neither counts none;
//   - a write whose outcome is refused counts one refused receipt (RefusedReceipts);
//   - every other outcome, a repeat, gap, transfer, registered and accounted one among them,
//     counts neither;
//   - and the rise of repeats, whatever the outcome, counts that many deliveries again
//     (DeliveredAgain).
//
// A legacy position (<sid>.legacy) and a value that is no native position count nothing.
type PositionReader struct {
	owner      *Owner
	partitions uint32
	consumer   *tailConsumer

	mu       sync.Mutex
	position map[string]native.NativePosition

	receipts, refused, deliveredAgain atomic.Uint64
}

// ReadPositions starts the owner's reader of envoy_session_positions for its partition of
// partitions.
func (o *Owner) ReadPositions(ctx context.Context, partitions uint32) (*PositionReader, error) {
	if partitions == 0 || o.cfg.Partition >= partitions {
		return nil, fmt.Errorf("store: partition %d is no partition of %d", o.cfg.Partition, partitions)
	}
	r := &PositionReader{owner: o, partitions: partitions, position: map[string]native.NativePosition{}}
	consumer, _, err := o.consumeTail(ctx, native.PositionsBucket, r.take)
	if err != nil {
		return nil, err
	}
	r.consumer = consumer
	return r, nil
}

// errLegacyPosition is a position key of the legacy path, which no receipt series reads.
var errLegacyPosition = errors.New("a legacy position")

// take weighs m against its key's position before it, and keeps it as the key's position.
func (r *PositionReader) take(m tailMessage) {
	sid, ctx, ok := strings.Cut(m.key, ".")
	if !ok || native.FanoutPartition(sid, r.partitions) != r.owner.cfg.Partition {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if m.removes {
		delete(r.position, m.key)
		return
	}
	next, err := nativePosition(ctx, m.data)
	if err != nil {
		if !errors.Is(err, errLegacyPosition) {
			r.owner.log.Warn("the position reader passed over a value that is no native position", "key", m.key, "seq", m.seq, "error", err)
		}
		return
	}
	before := r.position[m.key]
	r.position[m.key] = next
	if m.inTail {
		return
	}
	if next.Repeats > before.Repeats {
		r.deliveredAgain.Add(next.Repeats - before.Repeats)
	}
	switch next.Outcome {
	case native.OutcomeHandled:
		if next.ReadSeq > before.ReadSeq || next.MailboxSeq > before.MailboxSeq {
			r.receipts.Add(1)
		}
	case native.OutcomeRefused:
		r.refused.Add(1)
	}
}

// nativePosition decodes data, the position of a key whose context part is ctx, refusing a legacy
// position with errLegacyPosition.
func nativePosition(ctx string, data []byte) (native.NativePosition, error) {
	if ctx == native.LegacyPositionToken {
		return native.NativePosition{}, errLegacyPosition
	}
	return native.DecodeNativePosition(data)
}

// Receipts is how many receipts the reader counted.
func (r *PositionReader) Receipts() uint64 { return r.receipts.Load() }

// RefusedReceipts is how many refused receipts the reader counted.
func (r *PositionReader) RefusedReceipts() uint64 { return r.refused.Load() }

// DeliveredAgain is how many deliveries again the reader counted.
func (r *PositionReader) DeliveredAgain() uint64 { return r.deliveredAgain.Load() }

// Stop stops the reader; the owner's stop stops it too.
func (r *PositionReader) Stop() { r.consumer.end() }
