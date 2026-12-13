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
// the values of other partitions' sessions (native.FanoutPartition): a presence's session is its
// key's, and a native position's its mailbox subject's, since its key names none (TailSession). A
// bucket's tail is what it held once the consumer existed: the values a reader reads at or below
// the stream's last sequence then, read from the stream's leader with its information. In the
// read-once arm the router alone reads each bucket so (ReadTail), and hands each owner the values
// of its partition's sessions, which the owner's fed readers take (FeedPresence, FeedPositions).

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

// TailValue is one value of a bucket's stream a tail reader read (ReadTail): its key, its body,
// whether it deletes or purges its key, its stream sequence and stored time, whether it is a value
// of the bucket's tail (InTail), and whether the reader has read the bucket to its tail with it
// (ReachesTail). The read-once arm's router hands each to the owner of its session's partition
// (TailSession), whose fed readers take it (FeedPresence, FeedPositions); a value with no key only
// marks the tail read.
type TailValue struct {
	Key         string
	Data        []byte
	Removes     bool
	Seq         uint64
	StoredAt    time.Time
	InTail      bool
	ReachesTail bool
}

func (m tailMessage) value() TailValue {
	return TailValue{Key: m.key, Data: m.data, Removes: m.removes, Seq: m.seq, StoredAt: m.storedAt, InTail: m.inTail, ReachesTail: m.reachesTail}
}

func (v TailValue) message() tailMessage {
	return tailMessage{key: v.Key, data: v.Data, removes: v.Removes, seq: v.Seq, storedAt: v.StoredAt, inTail: v.InTail, reachesTail: v.ReachesTail}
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
	status, err := o.h.client.StreamStatus(ctx, stream, "")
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
			inTail:      meta.Sequence.Stream <= status.LastSequence,
			reachesTail: meta.Sequence.Stream >= status.LastSequence || meta.NumPending == 0,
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

// end stops the consumer; a fed reader has none, and end does nothing.
func (c *tailConsumer) end() {
	if c == nil {
		return
	}
	c.once.Do(func() { close(c.stop) })
}

// ReadTail reads bucket's stream as each tail reader reads it, through one ordered consumer from
// the newest value of each key and then each later write, every key's values whatever its
// partition, and hands each to take, one at a time and in stream order: the read-once arm's router
// reads envoy_presence and envoy_session_positions once so, for every partition. It reports whether
// the bucket held nothing when the consumer was made, its tail read already. stop ends the read,
// and the owner's stop ends it too.
func (o *Owner) ReadTail(ctx context.Context, bucket string, take func(TailValue)) (stop func(), empty bool, err error) {
	consumer, empty, err := o.consumeTail(ctx, bucket, func(m tailMessage) { take(m.value()) })
	if err != nil {
		return nil, false, err
	}
	return consumer.end, empty, nil
}

// TailSession is the session whose partition's owner reads v, a value of bucket's stream
// (ReadTail), and false for a value that names no session: of envoy_presence, the session its key,
// <sid>.<instance>, names; of envoy_session_positions, a native position's session, read from its
// mailbox subject (positionOf), since its key, n.<pkey>, is a digest that names none. A position's
// removal carries no value, so it names no session here: its session is that of the value it
// removes.
func TailSession(bucket string, v TailValue) (string, bool) {
	if bucket == native.PositionsBucket {
		if v.Removes {
			return "", false
		}
		_, sid, err := positionOf(v.Key, v.Data)
		return sid, err == nil
	}
	sid, _, ok := strings.Cut(v.Key, ".")
	return sid, ok && sid != ""
}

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

// FeedPresence is a presence reader of the owner's partition of partitions that reads no bucket
// itself: in the read-once arm, the router reads envoy_presence once for every partition and hands
// the owner each value of a key of its partition's sessions, which Take takes as ReadPresence's
// reader takes what its consumer delivers, and a value that reaches the tail.
func (o *Owner) FeedPresence(partitions uint32) (*PresenceReader, error) {
	if partitions == 0 || o.cfg.Partition >= partitions {
		return nil, fmt.Errorf("store: partition %d is no partition of %d", o.cfg.Partition, partitions)
	}
	return &PresenceReader{owner: o, partitions: partitions, tailed: make(chan struct{})}, nil
}

// Take takes v, a value of envoy_presence, as the reader takes each value its consumer delivers.
func (r *PresenceReader) Take(v TailValue) { r.take(v.message()) }

// Tailed reports whether the reader has read envoy_presence to its tail, after which
// CheckAbsence weighs absence at once.
func (r *PresenceReader) Tailed() bool {
	select {
	case <-r.tailed:
		return true
	default:
		return false
	}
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
// retirement requests core owes then (protocol.Partition.Tick). Its first check waits until the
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
// A legacy position (<sid>.legacy), a predecessor's progress (p.<pred>) and a value that is no
// native position of its key count nothing.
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

// FeedPositions is a position reader of the owner's partition of partitions that reads no bucket
// itself: in the read-once arm, the router reads envoy_session_positions once for every partition
// and hands the owner each value of a key of its partition's sessions, which Take weighs as
// ReadPositions' reader weighs what its consumer delivers.
func (o *Owner) FeedPositions(partitions uint32) (*PositionReader, error) {
	if partitions == 0 || o.cfg.Partition >= partitions {
		return nil, fmt.Errorf("store: partition %d is no partition of %d", o.cfg.Partition, partitions)
	}
	return &PositionReader{owner: o, partitions: partitions, position: map[string]native.NativePosition{}}, nil
}

// Take weighs v, a value of envoy_session_positions, as the reader weighs each value its consumer
// delivers.
func (r *PositionReader) Take(v TailValue) { r.take(v.message()) }

// errNoNativeKey is a key of envoy_session_positions that holds no native position: a legacy
// position's, <sid>.legacy, or a predecessor's progress, p.<pred>. No receipt series reads either.
var errNoNativeKey = errors.New("a key that holds no native position")

// take weighs m against its key's position before it, and keeps it as the key's position, where m
// is a native position of a session of the reader's partition; a removal forgets its key's
// position.
func (r *PositionReader) take(m tailMessage) {
	if m.removes {
		r.mu.Lock()
		delete(r.position, m.key)
		r.mu.Unlock()
		return
	}
	next, sid, err := positionOf(m.key, m.data)
	if err != nil {
		if !errors.Is(err, errNoNativeKey) {
			r.owner.log.Warn("the position reader passed over a value that is no native position of its key", "key", m.key, "seq", m.seq, "error", err)
		}
		return
	}
	if native.FanoutPartition(sid, r.partitions) != r.owner.cfg.Partition {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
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

// positionOf decodes data, the value of key in envoy_session_positions, as a native position, and
// reads its session from its mailbox subject: a native position's key, n.<pkey>, is a digest of
// its session and context (native.NativePositionKey), which names neither. It refuses a key that
// holds no native position with errNoNativeKey, read first since a session id may itself be n or
// p, and any other key, a value that is no native position, and a position whose session and
// context make another key than key.
func positionOf(key string, data []byte) (native.NativePosition, string, error) {
	head, rest, _ := strings.Cut(key, ".")
	switch {
	case rest == native.LegacyPositionToken, head == native.PredecessorProgressKeyToken:
		return native.NativePosition{}, "", errNoNativeKey
	case head != native.NativePositionKeyToken:
		return native.NativePosition{}, "", fmt.Errorf("%q is no key of a native position, %s.<pkey>", key, native.NativePositionKeyToken)
	}
	p, err := native.DecodeNativePosition(data)
	if err != nil {
		return native.NativePosition{}, "", err
	}
	own, err := p.Key()
	if err != nil {
		return native.NativePosition{}, "", err
	}
	if own != key {
		return native.NativePosition{}, "", fmt.Errorf("the position of %s is stored under %s, not under its key %s", p.MailboxSubject, key, own)
	}
	// DecodeNativePosition takes only a session context's mailbox subject, <prefix><sid>.<ctx>, and
	// a session id holds no dot.
	sid, _, _ := strings.Cut(strings.TrimPrefix(p.MailboxSubject, native.SessionMailboxPrefix), ".")
	return p, sid, nil
}

// Receipts is how many receipts the reader counted.
func (r *PositionReader) Receipts() uint64 { return r.receipts.Load() }

// RefusedReceipts is how many refused receipts the reader counted.
func (r *PositionReader) RefusedReceipts() uint64 { return r.refused.Load() }

// DeliveredAgain is how many deliveries again the reader counted.
func (r *PositionReader) DeliveredAgain() uint64 { return r.deliveredAgain.Load() }

// Stop stops the reader; the owner's stop stops it too.
func (r *PositionReader) Stop() { r.consumer.end() }
