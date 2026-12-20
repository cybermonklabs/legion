package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The readers. Each owner reads envoy_presence and envoy_session_positions, which the sessions'
// libraries write, through its partition's provisioned pull durable on each bucket's stream, which
// delivers every message from the sequence the owner resets it to, takes no acknowledgement and is
// never removed for inactivity; provisioning makes it and fan-out never creates one. The reader drops
// the values of other partitions' sessions (native.FanoutPartition): a presence's session is its
// key's, and a native position's its mailbox subject's, since its key names none.
//
// At each activation and takeover the owner reads the bucket stream's identity (its envoy_stream_id)
// and last sequence at the stream's leader, and refuses a bucket whose stream carries no identity.
// Where its checkpoint recorded the reader's position under that identity, at or below that last
// sequence, it resets the durable ($JS.API.CONSUMER.RESET) to the sequence after it; a recorded
// position past the last sequence shows a restore, and the owner takes it as it takes another
// identity's. Otherwise it resets the presence reader to the bucket's first sequence and the
// positions reader to the one after the bucket's last. A reader pulls one delivery, waiting at most
// readerWait, then at most readerBatch deliveries that are ready, waiting for none, and takes each
// only where its consumer sequence is the one after the last it took since its reset. A delivery
// past a skipped consumer sequence shows that another pull of the durable, a former owner's still
// outstanding, took the deliveries between; one at or below it shows that a former owner reset the
// durable. Either way the reader takes nothing more of that pull and resets the durable to the
// stream sequence after the last one it took, so it takes every write once and none twice.

// ReaderPosition is where a reader stands in its bucket's stream: the stream's identity, its
// bus.StreamIDMetadataKey metadata, and the last sequence the reader took, the one before its reset
// point before it took any (FanoutCheckpoint's presence and positions pairs).
type ReaderPosition struct {
	StreamID string
	Seq      uint64
}

// readerWait is how long a reader's pull of one delivery waits, which bounds how long a stopped
// owner's pull stays outstanding on its durable.
const readerWait = time.Second

// readerBatch is the most deliveries a reader's pull of the deliveries ready asks for; that pull
// waits for none.
const readerBatch = 256

// reader is an owner's reader of one bucket through its reader durable. Its goroutine (run) alone
// pulls, resets the durable after its first reset and hands take each delivery it takes, one at a
// time and in stream order.
type reader struct {
	owner    *Owner
	bucket   string
	stream   string
	durable  string
	consumer jetstream.Consumer
	take     func(readMessage)
	// identity is the bucket stream's identity, from is the sequence the reset named, and last the
	// stream's last sequence read at its leader after the reset.
	identity   string
	last, from uint64
	// at is the last stream sequence the reader took, from-1 before any, and delivered the consumer
	// sequence of the last delivery it took since its last reset; again is whether the durable is
	// to be reset before the next pull. Only run's goroutine reads and writes them after the start.
	at, delivered uint64
	again         bool

	stop chan struct{}
	once sync.Once
}

// readMessage is one value a reader took: its key, its body, whether it deletes or purges its key,
// and its stream sequence and stored time.
type readMessage struct {
	key      string
	data     []byte
	removes  bool
	seq      uint64
	storedAt time.Time
}

// openReader opens the owner's reader of bucket through durable: it reads the bucket stream's
// identity and last sequence at its leader, refusing a stream that carries no identity; resets
// durable to the sequence after recorded where recorded names that identity at or below that last
// sequence, and to fresh(last) otherwise; and reads the stream's last sequence at its leader again,
// after the reset, under the same identity. Its caller starts its pulls (run), which hand take each
// value and end at Stop or the owner's stop.
func (o *Owner) openReader(ctx context.Context, bucket, durable string, recorded ReaderPosition, fresh func(last uint64) uint64, take func(readMessage)) (*reader, error) {
	if err := o.Err(); err != nil {
		return nil, err
	}
	stream := "KV_" + bucket
	status, err := o.h.client.StreamStatus(ctx, stream, "")
	if err != nil {
		return nil, fmt.Errorf("store: read %s's identity and last sequence: %w", bucket, err)
	}
	if !native.ValidStreamID(status.ID) {
		return nil, fmt.Errorf("store: %s's stream %s carries no stream identity in %s, and an owner reads a bucket only under one", bucket, stream, bus.StreamIDMetadataKey)
	}
	from := fresh(status.LastSequence)
	if recorded.StreamID == status.ID && recorded.Seq <= status.LastSequence {
		from = recorded.Seq + 1
	}
	consumer, err := o.h.js.Consumer(ctx, stream, durable)
	if err != nil {
		return nil, fmt.Errorf("store: open %s's reader durable %s: %w", bucket, durable, err)
	}
	r := &reader{
		owner: o, bucket: bucket, stream: stream, durable: durable, consumer: consumer, take: take,
		identity: status.ID, from: from, at: from - 1, stop: make(chan struct{}),
	}
	if err := r.reset(ctx, from); err != nil {
		return nil, err
	}
	after, err := o.h.client.StreamStatus(ctx, stream, "")
	if err != nil {
		return nil, fmt.Errorf("store: read %s's last sequence after its reader's reset: %w", bucket, err)
	}
	if after.ID != status.ID {
		return nil, fmt.Errorf("store: %s's stream identity moved from %s to %s while its reader was reset", bucket, status.ID, after.ID)
	}
	r.last = after.LastSequence
	return r, nil
}

// reset resets the durable to deliver from from on, its next delivery's consumer sequence 1.
func (r *reader) reset(ctx context.Context, from uint64) error {
	ctx, cancel := bounded(ctx, r.owner.h.js)
	defer cancel()
	if _, err := r.owner.h.js.ResetConsumerToSequence(ctx, r.stream, r.durable, from); err != nil {
		return fmt.Errorf("store: reset %s's reader durable %s to %d: %w", r.bucket, r.durable, from, err)
	}
	r.delivered, r.again = 0, false
	return nil
}

// stopped reports whether the reader or its owner stopped.
func (r *reader) stopped() bool {
	select {
	case <-r.stop:
		return true
	case <-r.owner.ctx.Done():
		return true
	default:
		return false
	}
}

// pause waits readerWait, or until the reader stops.
func (r *reader) pause() {
	select {
	case <-r.stop:
	case <-r.owner.ctx.Done():
	case <-r.owner.clock.After(readerWait):
	}
}

// run pulls until the reader stops: one delivery, waiting at most readerWait, then every delivery
// ready, each taken while its consumer sequence follows the last one taken, and resets the durable
// past the last one taken once a delivery skips one.
func (r *reader) run() {
	for !r.stopped() {
		if r.again {
			if err := r.reset(r.owner.ctx, r.at+1); err != nil {
				if !r.stopped() {
					r.owner.log.Warn("a reader could not reset its durable past a skipped delivery; it resets again", "bucket", r.bucket, "durable", r.durable, "error", err)
					r.pause()
				}
				continue
			}
		}
		msg, err := r.consumer.Next(jetstream.FetchMaxWait(readerWait))
		switch {
		case errors.Is(err, nats.ErrTimeout) || errors.Is(err, jetstream.ErrNoMessages):
			continue
		case err != nil:
			if !r.stopped() {
				r.owner.log.Warn("a reader's pull failed; it pulls again", "bucket", r.bucket, "durable", r.durable, "error", err)
				r.pause()
			}
			continue
		}
		if r.stopped() {
			return
		}
		if !r.deliver(msg) {
			r.again = true
			continue
		}
		rest, err := r.consumer.FetchNoWait(readerBatch)
		if err != nil {
			if !r.stopped() {
				r.owner.log.Warn("a reader's pull failed; it pulls again", "bucket", r.bucket, "durable", r.durable, "error", err)
			}
			continue
		}
		for msg := range rest.Messages() {
			if !r.again && !r.stopped() && !r.deliver(msg) {
				r.again = true
			}
		}
		if err := rest.Error(); err != nil && !errors.Is(err, jetstream.ErrNoMessages) && !r.stopped() {
			r.owner.log.Warn("a reader's pull ended in an error; it pulls again", "bucket", r.bucket, "durable", r.durable, "error", err)
		}
	}
}

// deliver hands take msg where its consumer sequence follows the last one the reader took since its
// reset, and reports whether it did.
func (r *reader) deliver(msg jetstream.Msg) bool {
	meta, err := msg.Metadata()
	if err != nil {
		r.owner.log.Warn("a reader's delivery carried no metadata", "bucket", r.bucket, "subject", msg.Subject(), "error", err)
		return false
	}
	if meta.Sequence.Consumer != r.delivered+1 {
		return false
	}
	r.delivered, r.at = meta.Sequence.Consumer, meta.Sequence.Stream
	r.take(readMessage{
		key:      strings.TrimPrefix(msg.Subject(), "$KV."+r.bucket+"."),
		data:     msg.Data(),
		removes:  msg.Headers().Get(kvOperationHeader) != "",
		seq:      meta.Sequence.Stream,
		storedAt: meta.Timestamp,
	})
	return true
}

// end stops the reader.
func (r *reader) end() { r.once.Do(func() { close(r.stop) }) }

// Presence is one presence record a presence reader read: its session and the time the bucket
// stored it, which the protocol core weighs absence by.
type Presence struct {
	Session string
	At      time.Time
}

// PresenceReader is an owner's reader of envoy_presence: each presence of a session of the owner's
// partition from its reset point on. A record whose body is no presence of its key's session is
// passed over. It has read the bucket to its tail once it has taken a delivery at or past the
// stream's last sequence read at its leader after its reset, and at once where that sequence is
// below its reset point. Nothing the durable's own server reports, such as its pending count, marks
// the tail: a pull durable can sit on a follower behind the stream's leader.
type PresenceReader struct {
	r          *reader
	partitions uint32
	// tailed is closed once the reader has read the bucket to its tail.
	tailed     chan struct{}
	tailedOnce sync.Once

	mu   sync.Mutex
	read []Presence
	// at is the last stream sequence the reader took, whatever its key.
	at uint64

	// applied is the reader's position as of the last Apply, and appliedTail whether CheckAbsence
	// has applied the tail to its core; the arm's one goroutine alone reads and writes them.
	applied     ReaderPosition
	appliedTail bool
}

// ReadPresence starts the owner's reader of envoy_presence for its partition of partitions,
// through durable, the partition's reader durable: reset to the sequence after recorded where
// recorded names the bucket's identity at or below its last sequence, and to the bucket's first
// sequence otherwise.
func (o *Owner) ReadPresence(ctx context.Context, partitions uint32, durable string, recorded ReaderPosition) (*PresenceReader, error) {
	if partitions == 0 || o.cfg.Partition >= partitions {
		return nil, fmt.Errorf("store: partition %d is no partition of %d", o.cfg.Partition, partitions)
	}
	p := &PresenceReader{partitions: partitions, tailed: make(chan struct{})}
	r, err := o.openReader(ctx, native.PresenceBucket, durable, recorded, func(uint64) uint64 { return 1 }, p.take)
	if err != nil {
		return nil, err
	}
	p.r, p.at = r, r.from-1
	p.applied = ReaderPosition{StreamID: r.identity, Seq: r.from - 1}
	if r.last < r.from {
		p.tailedOnce.Do(func() { close(p.tailed) })
	}
	go r.run()
	return p, nil
}

// Tailed reports whether the reader has read envoy_presence to its tail, after which CheckAbsence
// weighs absence at once.
func (p *PresenceReader) Tailed() bool {
	select {
	case <-p.tailed:
		return true
	default:
		return false
	}
}

// take keeps m where it is a presence of a session of the reader's partition, and marks the tail
// read where m reaches it.
func (p *PresenceReader) take(m readMessage) {
	owner := p.r.owner
	var presence *Presence
	if sid, _, ok := strings.Cut(m.key, "."); ok && !m.removes && native.FanoutPartition(sid, p.partitions) == owner.cfg.Partition {
		decoded, err := native.DecodePresence(m.data)
		switch {
		case err != nil:
			owner.log.Warn("the presence reader passed over a value that is no presence", "key", m.key, "seq", m.seq, "error", err)
		case decoded.SessionID != sid:
			owner.log.Warn("the presence reader passed over a presence of another session than its key's", "key", m.key, "seq", m.seq, "session", decoded.SessionID)
		default:
			presence = &Presence{Session: sid, At: m.storedAt}
		}
	}
	p.mu.Lock()
	if presence != nil {
		p.read = append(p.read, *presence)
	}
	p.at = m.seq
	p.mu.Unlock()
	if m.seq >= p.r.last {
		p.tailedOnce.Do(func() { close(p.tailed) })
	}
}

// Stop stops the reader; the owner's stop stops it too.
func (p *PresenceReader) Stop() { p.r.end() }

// Apply applies to core each presence the reader read since the last Apply, in the order read
// (protocol.Partition.Presence), and moves the reader's applied position (Applied) to the last
// sequence it took.
func (p *PresenceReader) Apply(core *protocol.Partition) {
	p.mu.Lock()
	read, at := p.read, p.at
	p.read = nil
	p.mu.Unlock()
	for _, presence := range read {
		core.Presence(presence.Session, presence.At)
	}
	p.applied.Seq = at
}

// Applied is the reader's position as of the last Apply: the last sequence of envoy_presence the
// reader took whose presence, where it is one of the partition's, the core holds. The arm reads it
// from the goroutine that runs core, with each state of the core a checkpoint carries.
func (p *PresenceReader) Applied() ReaderPosition { return p.applied }

// CheckAbsence is the owner's check of absence at now, the active-owner stream-time clock: the
// retirement requests core owes then (protocol.Partition.Tick). Its first check waits until the
// reader has read envoy_presence to its tail, applies what it read to core and marks the tail read
// (protocol.Partition.PresenceTailRead), so no context's absence is weighed before its session's
// newest presence is. Each check applies every presence read since the last one first (Apply). The
// arm calls it from the one goroutine that runs core. A stopped owner checks nothing and answers
// its stop.
func (p *PresenceReader) CheckAbsence(ctx context.Context, core *protocol.Partition, now time.Time) ([]protocol.Write, error) {
	owner := p.r.owner
	if !p.appliedTail {
		select {
		case <-p.tailed:
		case <-owner.ctx.Done():
			return nil, owner.Err()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		p.Apply(core)
		core.PresenceTailRead()
		p.appliedTail = true
	}
	if err := owner.Err(); err != nil {
		return nil, err
	}
	p.Apply(core)
	return core.Tick(now), nil
}

// PositionReader is an owner's reader of envoy_session_positions: each native context position of
// a session of the owner's partition from its reset point on, which it counts into the receipt
// series. Each write is weighed against the position of its key the reader read since its reset,
// none for a key it has not read:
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
	r          *reader
	partitions uint32

	mu       sync.Mutex
	position map[string]native.NativePosition
	// at is the last stream sequence the reader took, whatever its key, and weighed the last one
	// that held a position of a session of the partition, 0 for none.
	at, weighed uint64

	receipts, refused, deliveredAgain atomic.Uint64
}

// ReadPositions starts the owner's reader of envoy_session_positions for its partition of
// partitions, through durable, the partition's reader durable: reset to the sequence after recorded
// where recorded names the bucket's identity at or below its last sequence, and to the one after the
// bucket's last sequence otherwise, so a first start counts nothing of the writes the bucket held
// before it.
func (o *Owner) ReadPositions(ctx context.Context, partitions uint32, durable string, recorded ReaderPosition) (*PositionReader, error) {
	if partitions == 0 || o.cfg.Partition >= partitions {
		return nil, fmt.Errorf("store: partition %d is no partition of %d", o.cfg.Partition, partitions)
	}
	p := &PositionReader{partitions: partitions, position: map[string]native.NativePosition{}}
	r, err := o.openReader(ctx, native.PositionsBucket, durable, recorded, func(last uint64) uint64 { return last + 1 }, p.take)
	if err != nil {
		return nil, err
	}
	p.r, p.at = r, r.from-1
	go r.run()
	return p, nil
}

// errNoNativeKey is a key of envoy_session_positions that holds no native position: a legacy
// position's, <sid>.legacy, or a predecessor's progress, p.<pred>. No receipt series reads either.
var errNoNativeKey = errors.New("a key that holds no native position")

// take weighs m against its key's position before it, and keeps it as the key's position, where m
// is a native position of a session of the reader's partition; a removal forgets its key's
// position.
func (p *PositionReader) take(m readMessage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.at = m.seq
	if m.removes {
		delete(p.position, m.key)
		return
	}
	next, sid, err := positionOf(m.key, m.data)
	if err != nil {
		if !errors.Is(err, errNoNativeKey) {
			p.r.owner.log.Warn("the position reader passed over a value that is no native position of its key", "key", m.key, "seq", m.seq, "error", err)
		}
		return
	}
	if native.FanoutPartition(sid, p.partitions) != p.r.owner.cfg.Partition {
		return
	}
	before := p.position[m.key]
	p.position[m.key] = next
	p.weighed = m.seq
	if next.Repeats > before.Repeats {
		p.deliveredAgain.Add(next.Repeats - before.Repeats)
	}
	switch next.Outcome {
	case native.OutcomeHandled:
		if next.ReadSeq > before.ReadSeq || next.MailboxSeq > before.MailboxSeq {
			p.receipts.Add(1)
		}
	case native.OutcomeRefused:
		p.refused.Add(1)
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

// Position is the reader's position: the last sequence of envoy_session_positions it took and
// weighed, under the bucket's identity.
func (p *PositionReader) Position() ReaderPosition {
	p.mu.Lock()
	defer p.mu.Unlock()
	return ReaderPosition{StreamID: p.r.identity, Seq: p.at}
}

// Weighed is the sequence of the last write of a session of the partition the reader weighed, 0
// for none: a checkpoint is due once it moves, so the position a successor resets to covers each
// receipt counted.
func (p *PositionReader) Weighed() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.weighed
}

// Receipts is how many receipts the reader counted.
func (p *PositionReader) Receipts() uint64 { return p.receipts.Load() }

// RefusedReceipts is how many refused receipts the reader counted.
func (p *PositionReader) RefusedReceipts() uint64 { return p.refused.Load() }

// DeliveredAgain is how many deliveries again the reader counted.
func (p *PositionReader) DeliveredAgain() uint64 { return p.deliveredAgain.Load() }

// Stop stops the reader; the owner's stop stops it too.
func (p *PositionReader) Stop() { p.r.end() }
