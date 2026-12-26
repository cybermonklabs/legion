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
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The readers. Each owner reads envoy_presence and envoy_session_positions, which the sessions'
// libraries write, through its partition's provisioned pull durable on each bucket's stream, which
// delivers every message from the sequence the owner resets it to, takes no acknowledgement and is
// never removed for inactivity; provisioning makes it and fan-out never creates one. The reader drops
// the values of other partitions' sessions (native.FanoutPartition): a presence's session is its
// key's, and a native position's its mailbox subject's, since its key names none.
//
// The owner reads each bucket stream's identity (its envoy_stream_id) and last sequence at the
// stream's leader at each activation and takeover, again whenever its reader shows a restore
// signal (a delivery whose consumer or stream sequence goes back, a failed pull such as a lost
// durable's, or a check of absence whose own read does not hold the reader's position), and at
// least once each bucketCheckEvery while it runs; it refuses a bucket whose stream carries no
// identity. A read holds the reader's position (holds) where it names the position's identity
// with a last sequence at or past its sequence. A read that does not shows a restore of the bucket,
// which gives it a new identity, or a recovery that lost writes under its old one; a held move to
// another account keeps both the identity and the sequences, so nothing else, the stream's Created
// time among them, decides one. At activation the position is the one the checkpoint recorded,
// and a read that holds it resets the durable ($JS.API.CONSUMER.RESET) to the sequence after it.
// Otherwise, and at once while the owner runs, the presence reader is reset to sequence 1, so it
// reads every presence the bucket holds, and the positions reader past restored_through of the
// restore whose recovery record gave the stream its identity now, where that record's predecessor
// is the position's identity, so it counts each write since the restore and none the restore
// brought back; and otherwise past the stream's last sequence, so a first start, or a restore no
// record links to the position, counts no write the bucket held before. A reader pulls one
// delivery, waiting at most readerWait, then at most readerBatch deliveries that are ready, waiting
// for none, and takes each only where its consumer sequence is the one after the last it took since
// its reset and its stream sequence is past the last it took. A delivery past a skipped consumer
// sequence shows that another pull of the durable, a former owner's still outstanding, took the
// deliveries between; one at or below it shows that a former owner reset the durable, or that the
// durable was made again. Either way the reader takes nothing more of that pull and resets the
// durable to the stream sequence after the last one it took, so it takes every write once and none
// twice. Since the durable takes no acknowledgement, a delivery lost on its way, as one the server
// sends while the reader's pull expires is, counts as delivered and comes no more, and no later
// delivery shows it where nothing is written after it: so the reader resets the durable the same
// way after a pull of one delivery that ends with none where, as that pull began, it stood below a
// last sequence of the stream that a read at the leader answered, its own latest read again
// (checkBucket, at least each bucketCheckEvery) or the one a check of absence waits for.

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

// bucketCheckEvery is the longest a running reader goes without reading its bucket stream's
// identity and last sequence at the leader again, on its owner's clock.
const bucketCheckEvery = time.Minute

// holds reports whether status, a read of a bucket's stream at its leader, holds position: the
// position's identity, with a last sequence at or past the position's sequence.
func holds(status bus.StreamStatus, position ReaderPosition) bool {
	return status.ID == position.StreamID && position.Seq <= status.LastSequence
}

// reader is an owner's reader of one bucket through its reader durable. Its goroutine (run) alone
// pulls, reads the bucket stream again, resets the durable after its first reset and hands take
// each delivery it takes, one at a time and in stream order.
type reader struct {
	owner    *Owner
	bucket   string
	stream   string
	durable  string
	consumer jetstream.Consumer
	take     func(readMessage)
	// start is the sequence the reader starts from after a read of its bucket's stream that does
	// not hold position, and restarted hands the bucket's reader the identity and the sequence a
	// restore seen while the owner runs reset the durable to, and whether the identity is new.
	start     func(status bus.StreamStatus, position ReaderPosition) (uint64, error)
	restarted func(identity string, from uint64, replaced bool)
	// identity is the bucket stream's identity and from the sequence the last reset named.
	identity string
	from     uint64
	maxAge   time.Duration
	// at is the last stream sequence the reader took, from-1 before any, and delivered the consumer
	// sequence of the last delivery it took since its last reset; again is whether the durable is
	// to be reset before the next pull, checkAt when the stream is read again at the latest, and
	// last the stream's last sequence as the latest of those reads answered it (tailOf), 0 before
	// the first. Only run's goroutine reads and writes them after the start.
	at, delivered uint64
	again         bool
	checkAt       time.Time
	last          uint64
	// checkWaits, where the bucket's reader sets it, reports whether a check of its own waits for a
	// sequence a read of the stream at its leader answered and the reader has not taken.
	checkWaits func() bool
	// signaled asks run to read the bucket's stream again before its next pull.
	signaled atomic.Bool

	stop chan struct{}
	once sync.Once
}

// readMessage is one value a reader took: its key, its body, whether it deletes or purges its key,
// whether it is a subject-delete marker the stream wrote, and its stream sequence and stored time.
type readMessage struct {
	key      string
	data     []byte
	removes  bool
	marker   bool
	seq      uint64
	storedAt time.Time
}

// openReader opens the owner's reader of bucket through durable: it reads the bucket stream's
// identity and last sequence at its leader, refusing a stream that carries no identity, and the
// durable's information, both reads sent together, and once both are answered resets durable to
// the sequence after recorded where the stream's read holds recorded, and to the sequence start
// answers for that read otherwise. Its caller starts its pulls (run), which hand take each value,
// hand restarted each restore they see, and end at Stop or the owner's stop.
func (o *Owner) openReader(ctx context.Context, bucket, durable string, recorded ReaderPosition, start func(bus.StreamStatus, ReaderPosition) (uint64, error), restarted func(string, uint64, bool), take func(readMessage)) (*reader, error) {
	if err := o.Err(); err != nil {
		return nil, err
	}
	if err := o.h.mayServe(ctx); err != nil {
		return nil, err
	}
	stream := "KV_" + bucket
	var status bus.StreamStatus
	var consumer jetstream.Consumer
	var statusErr, consumerErr error
	var reads sync.WaitGroup
	opens, cancel := context.WithTimeout(ctx, OpenRequestWait)
	defer cancel()
	reads.Go(func() { status, statusErr = o.h.status(opens, stream, "") })
	reads.Go(func() { consumer, consumerErr = o.h.js.Consumer(opens, stream, durable) })
	reads.Wait()
	if statusErr != nil {
		return nil, fmt.Errorf("store: read %s's identity and last sequence: %w", bucket, statusErr)
	}
	if !native.ValidStreamID(status.ID) {
		return nil, fmt.Errorf("store: %s's stream %s carries no stream identity in %s, and an owner reads a bucket only under one", bucket, stream, bus.StreamIDMetadataKey)
	}
	if consumerErr != nil {
		return nil, fmt.Errorf("store: open %s's reader durable %s: %w", bucket, durable, consumerErr)
	}
	from := recorded.Seq + 1
	if !holds(status, recorded) {
		var err error
		if from, err = start(status, recorded); err != nil {
			return nil, fmt.Errorf("store: where %s's reader starts: %w", bucket, err)
		}
	}
	r := &reader{
		owner: o, bucket: bucket, stream: stream, durable: durable, consumer: consumer, take: take,
		start: start, restarted: restarted, identity: status.ID, from: from, at: from - 1, maxAge: status.MaxAge,
		checkAt: o.clock.Now().Add(bucketCheckEvery), stop: make(chan struct{}),
	}
	if err := r.reset(ctx, from); err != nil {
		return nil, err
	}
	return r, nil
}

// reset resets the durable to deliver from from on, its next delivery's consumer sequence 1.
func (r *reader) reset(ctx context.Context, from uint64) error {
	if err := r.owner.h.mayServe(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, OpenRequestWait)
	defer cancel()
	if _, err := r.owner.h.js.ResetConsumerToSequence(ctx, r.stream, r.durable, from); err != nil {
		return fmt.Errorf("store: reset %s's reader durable %s to %d: %w", r.bucket, r.durable, from, err)
	}
	r.delivered, r.again = 0, false
	return nil
}

// checkBucket reads the bucket stream's identity and last sequence at its leader, and keeps the
// last sequence as the reader's last. Where the read does not hold the reader's position, a restore
// while the owner runs, it resets the durable to where the reader starts after that restore (start)
// and hands the bucket's reader the identity and that sequence (restarted). A read that fails, or
// names no identity, leaves the signal set, so run reads again before it pulls.
func (r *reader) checkBucket() error {
	r.signaled.Store(false)
	status, err := r.owner.h.status(r.owner.ctx, r.stream, "")
	if err == nil && !native.ValidStreamID(status.ID) {
		err = fmt.Errorf("store: %s's stream %s carries no stream identity in %s", r.bucket, r.stream, bus.StreamIDMetadataKey)
	}
	if err != nil {
		r.signaled.Store(true)
		return err
	}
	r.checkAt, r.last = r.owner.clock.Now().Add(bucketCheckEvery), tailOf(status)
	position := ReaderPosition{StreamID: r.identity, Seq: r.at}
	if holds(status, position) {
		return nil
	}
	from, err := r.start(status, position)
	if err == nil {
		err = r.reset(r.owner.ctx, from)
	}
	if err != nil {
		r.signaled.Store(true)
		return err
	}
	r.owner.log.Info("a reader's bucket stream no longer holds its position, a restore or a stale answer of its leader; it resets as a restore asks",
		"bucket", r.bucket, "identity", status.ID, "last", status.LastSequence, "was", r.identity, "at", r.at, "from", from)
	replaced := status.ID != r.identity
	r.identity, r.from, r.at = status.ID, from, from-1
	r.restarted(status.ID, from, replaced)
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

// tailOf is the last sequence status, a read of a bucket's stream at its leader, names, and 0 where
// the stream holds no message, so no reader stands below it.
func tailOf(status bus.StreamStatus) uint64 {
	if status.FirstSequence > status.LastSequence {
		return 0
	}
	return status.LastSequence
}

// behind reports whether the reader stands below a last sequence a read of its stream at the
// leader answered: its own latest read's (last), or one a check of its bucket's reader waits for
// (checkWaits).
func (r *reader) behind() bool {
	return r.at < r.last || r.checkWaits != nil && r.checkWaits()
}

// run pulls until the reader stops: one delivery, waiting at most readerWait, then every delivery
// ready, each taken while its consumer sequence follows the last one taken, and resets the durable
// past the last one taken once a delivery skips one, or once a pull of one delivery that began
// below a last sequence the leader answered (behind) ends with none. Before a pull it reads the
// bucket's stream again (checkBucket) where a restore signal asked for it or bucketCheckEvery has
// passed since the last read.
func (r *reader) run() {
	for !r.stopped() {
		if r.signaled.Load() || !r.owner.clock.Now().Before(r.checkAt) {
			if err := r.checkBucket(); err != nil {
				if !r.stopped() {
					r.owner.log.Warn("a reader could not read its bucket's identity and last sequence at the leader; it reads them again before it pulls", "bucket", r.bucket, "error", err)
					r.pause()
				}
				continue
			}
		}
		if r.again {
			if err := r.reset(r.owner.ctx, r.at+1); err != nil {
				if !r.stopped() {
					r.owner.log.Warn("a reader could not reset its durable past the last delivery it took; it resets again", "bucket", r.bucket, "durable", r.durable, "error", err)
					r.pause()
				}
				continue
			}
		}
		behind := r.behind()
		msg, err := r.consumer.Next(jetstream.FetchMaxWait(readerWait))
		switch {
		case errors.Is(err, nats.ErrTimeout) || errors.Is(err, jetstream.ErrNoMessages):
			// The durable takes no acknowledgement, so a delivery lost on its way, as one the server
			// sends while the pull expires is, counts as delivered and comes no more: a pull that
			// began behind and ended with none resets the durable past the last one taken. A
			// durable on a follower that lags the leader lost nothing and resets again at each
			// such pull, which is safe: each reset names the sequence after the last one taken,
			// so the reader takes no write twice and passes over none.
			r.again = behind
			continue
		case err != nil:
			r.signaled.Store(true)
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
			r.signaled.Store(true)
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
			r.signaled.Store(true)
			r.owner.log.Warn("a reader's pull ended in an error; it pulls again", "bucket", r.bucket, "durable", r.durable, "error", err)
		}
	}
}

// deliver hands take msg where its consumer sequence follows the last one the reader took since its
// reset and its stream sequence is past the last one it took, and reports whether it did. A
// delivery whose consumer or stream sequence goes back is a restore signal too.
func (r *reader) deliver(msg jetstream.Msg) bool {
	meta, err := msg.Metadata()
	if err != nil {
		r.owner.log.Warn("a reader's delivery carried no metadata", "bucket", r.bucket, "subject", msg.Subject(), "error", err)
		return false
	}
	if meta.Sequence.Consumer <= r.delivered || meta.Sequence.Stream <= r.at {
		r.signaled.Store(true)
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
		marker:   msg.Headers().Get(jetstream.MarkerReasonHeader) != "",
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
// passed over. Each check of absence (CheckAbsence) reads the stream's last sequence at its leader
// once and weighs absence only once the reader has taken a delivery at or past it. Nothing the
// durable's own server reports, such as its pending count, takes the place of that read: a pull
// durable can sit on a follower minutes behind the stream's leader, whose pending count is then
// 0 with the leader's newest presences undelivered. Nor is the last sequence read again as
// deliveries come: under steady presence writes a sequence read after each delivery stays ahead of
// a lagging durable, and the check would never end. While a check waits, the reader resets its
// durable past the last presence it took after each pull of one delivery that ends with none
// (reader.run), so a delivery lost on its way, which the durable never sends again, holds the check
// up only until the pull after that reset.
//
// The reader also keeps, for each session of the partition, the stored time of the last write of
// each of its presence keys whose last entry it took is a write, which Present weighs: a delete,
// a purge or a subject-delete marker ends that key's presence. It keeps only what its own
// deliveries showed, so an owner that has not yet taken a session's write counts the session as
// having no presence, and a restore of the bucket, which reads every entry again from the first,
// forgets each.
type PresenceReader struct {
	r          *reader
	partitions uint32
	maxAge     time.Duration

	mu   sync.Mutex
	read []Presence
	// identity is the bucket stream's identity the reader reads and at the last stream sequence it
	// took there, whatever its key; wait is the check under way's wait, nil while none waits.
	identity  string
	at        uint64
	wait      *tailWait
	written   map[string]map[string]time.Time
	keys      int
	pruneFrom int

	// applied is the reader's position as of the last Apply, and appliedTail whether CheckAbsence
	// has applied the tail to its core; the arm's one goroutine alone reads and writes them.
	applied     ReaderPosition
	appliedTail bool
}

// tailWait is a check of absence waiting for the reader: until is the last sequence the check
// read, reached is closed once the reader takes it or restarts, and restarted is whether a restart
// closed it.
type tailWait struct {
	until     uint64
	reached   chan struct{}
	restarted bool
}

// ReadReaders starts both of the owner's readers for its partition of partitions at once:
// envoy_presence's through presenceDurable from presenceAt (ReadPresence), and
// envoy_session_positions' through positionsDurable from positionsAt (ReadPositions). It answers
// once both have answered; where either fails, it stops the one that started and answers the
// failures.
func (o *Owner) ReadReaders(ctx context.Context, partitions uint32, presenceDurable string, presenceAt ReaderPosition, positionsDurable string, positionsAt ReaderPosition) (*PresenceReader, *PositionReader, error) {
	var presence *PresenceReader
	var positions *PositionReader
	var presenceErr, positionsErr error
	var opens sync.WaitGroup
	opens.Go(func() { presence, presenceErr = o.ReadPresence(ctx, partitions, presenceDurable, presenceAt) })
	opens.Go(func() { positions, positionsErr = o.ReadPositions(ctx, partitions, positionsDurable, positionsAt) })
	opens.Wait()
	if err := errors.Join(presenceErr, positionsErr); err != nil {
		if presence != nil {
			presence.Stop()
		}
		if positions != nil {
			positions.Stop()
		}
		return nil, nil, err
	}
	return presence, positions, nil
}

// ReadPresence starts the owner's reader of envoy_presence for its partition of partitions,
// through durable, the partition's reader durable: reset to the sequence after recorded where the
// bucket's stream holds recorded, and to sequence 1, the bucket's first stored message on,
// otherwise, and again to sequence 1 whenever it runs into a restore of the bucket.
func (o *Owner) ReadPresence(ctx context.Context, partitions uint32, durable string, recorded ReaderPosition) (*PresenceReader, error) {
	if partitions == 0 || o.cfg.Partition >= partitions {
		return nil, fmt.Errorf("store: partition %d is no partition of %d", o.cfg.Partition, partitions)
	}
	p := &PresenceReader{partitions: partitions, written: map[string]map[string]time.Time{}, pruneFrom: presencePruneFrom}
	whole := func(bus.StreamStatus, ReaderPosition) (uint64, error) { return 1, nil }
	r, err := o.openReader(ctx, native.PresenceBucket, durable, recorded, whole, p.restart, p.take)
	if err != nil {
		return nil, err
	}
	p.r, p.identity, p.at, p.maxAge = r, r.identity, r.from-1, r.maxAge
	p.applied = ReaderPosition{StreamID: r.identity, Seq: r.from - 1}
	r.checkWaits = p.checkWaits
	go r.run()
	return p, nil
}

// checkWaits reports whether a check of absence waits for a sequence the reader has not taken; a
// restart ends such a wait.
func (p *PresenceReader) checkWaits() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wait != nil
}

// restart takes the reader's reset to from under identity, after a restore seen while the owner
// runs: a check of absence waiting for a sequence of the stream before it ends without weighing
// anything, and the writes the reader kept for Present are forgotten, since it reads the bucket
// again from its first entry. The presences read before it stay to be applied: the core keeps
// each session's later time (protocol.Partition.Presence).
func (p *PresenceReader) restart(identity string, from uint64, _ bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.identity, p.at = identity, from-1
	clear(p.written)
	p.keys = 0
	if w := p.wait; w != nil {
		w.restarted = true
		close(w.reached)
		p.wait = nil
	}
}

// take keeps m where it is a presence of a session of the reader's partition, keeps or forgets
// its key's write for Present, and ends the wait of a check whose last sequence m reaches.
func (p *PresenceReader) take(m readMessage) {
	owner := p.r.owner
	var presence *Presence
	sid, _, ok := strings.Cut(m.key, ".")
	mine := ok && native.FanoutPartition(sid, p.partitions) == owner.cfg.Partition
	if mine && !m.removes && !m.marker {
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
	if mine {
		p.keep(sid, m.key, presence != nil, m.storedAt)
	}
	p.at = m.seq
	if w := p.wait; w != nil && p.at >= w.until {
		close(w.reached)
		p.wait = nil
	}
	p.mu.Unlock()
}

const presencePruneFrom = 1024

func (p *PresenceReader) keep(sid, key string, write bool, at time.Time) {
	keys := p.written[sid]
	if !write {
		if _, ok := keys[key]; ok {
			delete(keys, key)
			p.keys--
			if len(keys) == 0 {
				delete(p.written, sid)
			}
		}
		return
	}
	if keys == nil {
		keys = map[string]time.Time{}
		p.written[sid] = keys
	}
	if _, ok := keys[key]; !ok {
		p.keys++
	}
	keys[key] = at
	if p.maxAge <= 0 || p.keys < p.pruneFrom {
		return
	}
	for s, kept := range p.written {
		for k, written := range kept {
			if at.Sub(written) >= p.maxAge {
				delete(kept, k)
				p.keys--
			}
		}
		if len(kept) == 0 {
			delete(p.written, s)
		}
	}
	p.pruneFrom = max(2*p.keys, presencePruneFrom)
}

// Present reports whether session sid has presence at now, by the rule fan-out's hold gauges
// apply: the last entry the reader took of one of the session's presence keys is a write, not a
// delete, a purge or a subject-delete marker, and less than envoy_presence's age limit, as the
// owner read it at its activation, has passed between that write's stored time and now; a bucket
// with no age limit keeps a write until its key's next entry. It is safe from any goroutine.
func (p *PresenceReader) Present(sid string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, at := range p.written[sid] {
		if p.maxAge <= 0 || now.Sub(at) < p.maxAge {
			return true
		}
	}
	return false
}

// Stop stops the reader; the owner's stop stops it too.
func (p *PresenceReader) Stop() { p.r.end() }

// Apply applies to core each presence the reader read since the last Apply, in the order read
// (protocol.Partition.Presence), and moves the reader's applied position (Applied) to the last
// sequence it took, under the identity it reads.
func (p *PresenceReader) Apply(core *protocol.Partition) {
	p.mu.Lock()
	read, applied := p.read, ReaderPosition{StreamID: p.identity, Seq: p.at}
	p.read = nil
	p.mu.Unlock()
	for _, presence := range read {
		core.Presence(presence.Session, presence.At)
	}
	p.applied = applied
}

// Applied is the reader's position as of the last Apply: the last sequence of envoy_presence the
// reader took whose presence, where it is one of the partition's, the core holds. The arm reads it
// from the goroutine that runs core, with each state of the core a checkpoint carries.
func (p *PresenceReader) Applied() ReaderPosition { return p.applied }

// CheckAbsence is the owner's check of absence at now, the active-owner stream-time clock: the
// retirement requests core owes then (protocol.Partition.Tick). It reads envoy_presence's identity
// and last sequence at the stream's leader, once, and waits until the reader has taken a delivery
// at or past that sequence, or at once where the stream holds no message; a delivery lost on its
// way to the reader holds it up until the reader's reset after its next pull with none
// (reader.run). Then it applies to core every presence read since the last check (Apply), marks
// the tail read at its first check (protocol.Partition.PresenceTailRead) and ticks core, so no
// context's absence is weighed before its session's newest presence the leader held when the check
// began. A check that does not get there checks nothing, so core's clocks count nothing until a
// later check reads the tail: a read that gets no answer; a read that does not hold the reader's
// position, a restore of the bucket, which signals the reader to read the bucket again and reset as
// the restore asks; and a wait the reader's reset after such a restore ends. The arm calls it from
// the one goroutine that runs core. A stopped owner checks nothing and answers its stop.
func (p *PresenceReader) CheckAbsence(ctx context.Context, core *protocol.Partition, now time.Time) ([]protocol.Write, error) {
	owner := p.r.owner
	if err := owner.Err(); err != nil {
		return nil, err
	}
	tail, err := owner.h.status(ctx, p.r.stream, "")
	if err != nil {
		if stop := owner.Err(); stop != nil {
			return nil, stop
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		owner.log.Warn("the presence reader could not read envoy_presence's last sequence at its leader; the owner checks absence again at its next check", "error", err)
		return nil, nil
	}
	p.mu.Lock()
	position := ReaderPosition{StreamID: p.identity, Seq: p.at}
	if !holds(tail, position) {
		p.mu.Unlock()
		p.r.signaled.Store(true)
		owner.log.Warn("envoy_presence's stream no longer holds the presence reader's position, a restore of the bucket or a stale answer of its leader; the reader resets as a restore asks, and the owner checks absence again at its next check",
			"identity", tail.ID, "last", tail.LastSequence, "reader", position.StreamID, "at", position.Seq)
		return nil, nil
	}
	var w *tailWait
	if tail.FirstSequence <= tail.LastSequence && position.Seq < tail.LastSequence {
		w = &tailWait{until: tail.LastSequence, reached: make(chan struct{})}
		p.wait = w
	}
	p.mu.Unlock()
	if w != nil {
		select {
		case <-w.reached:
		case <-owner.ctx.Done():
			return nil, owner.Err()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if w.restarted {
			return nil, nil
		}
	}
	if err := owner.Err(); err != nil {
		return nil, err
	}
	p.Apply(core)
	if !p.appliedTail {
		core.PresenceTailRead()
		p.appliedTail = true
	}
	return core.Tick(now), nil
}

// PositionReader is an owner's reader of envoy_session_positions: each native context position of
// a session of the owner's partition from its reset point on, which it counts into the receipt
// series. Each write is weighed against the position of its key the reader read since its reset,
// none for a key it has not read; a restore that gives the bucket a new identity forgets every
// position read before it:
//
//   - a write whose outcome is handled and that raises read_seq, mailbox_seq or both counts one
//     receipt (Receipts), a handled copy from another mailbox, which raises only read_seq and
//     source_seq, included, and one that raises neither counts none. Read_seq is weighed against
//     the key's last read_seq only under the same registration (registration_seq and
//     registration_stream) and mailbox stream, and mailbox_seq against the last mailbox_seq only
//     under the same mailbox stream; otherwise each is weighed against 0. The bucket keeps one
//     message a key, so a registration's or a new mailbox stream's own write may be replaced before
//     the reader reads it, and the handled write after it still raises the new cursor from 0;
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
	// identity is the bucket stream's identity the reader reads, at the last stream sequence it took
	// there, whatever its key, and weighed the last one that held a position of a session of the
	// partition, 0 for none.
	identity    string
	at, weighed uint64

	receipts, refused, deliveredAgain atomic.Uint64
}

// ReadPositions starts the owner's reader of envoy_session_positions for its partition of
// partitions, through durable, the partition's reader durable: reset to the sequence after recorded
// where the bucket's stream holds recorded, and otherwise where positionsStart says, and again
// where positionsStart says whenever it runs into a restore of the bucket.
func (o *Owner) ReadPositions(ctx context.Context, partitions uint32, durable string, recorded ReaderPosition) (*PositionReader, error) {
	if partitions == 0 || o.cfg.Partition >= partitions {
		return nil, fmt.Errorf("store: partition %d is no partition of %d", o.cfg.Partition, partitions)
	}
	p := &PositionReader{partitions: partitions, position: map[string]native.NativePosition{}}
	r, err := o.openReader(ctx, native.PositionsBucket, durable, recorded, positionsStart, p.restart, p.take)
	if err != nil {
		return nil, err
	}
	p.r, p.identity, p.at = r, r.identity, r.from-1
	go r.run()
	return p, nil
}

// positionsStart is where a positions reader starts after status, a read of the bucket's stream
// that does not hold position: past restored_through of the restore that gave the stream its
// identity now, where position names another identity and that restore's recovery record names
// position's identity as its predecessor (listenerwire.RecoveryChain.Restore), so it counts each
// write since the restore once and none the restore brought back; and otherwise past the stream's
// last sequence, so it counts no write the bucket held before: with no checkpoint, under an
// identity no record links to position's, and past the last sequence under the same identity.
func positionsStart(status bus.StreamStatus, position ReaderPosition) (uint64, error) {
	if position.StreamID != "" && position.StreamID != status.ID {
		chain, err := listenerwire.DecodeRecoveryChain("KV_"+native.PositionsBucket, status.ID, status.Metadata)
		if err != nil {
			return 0, err
		}
		if link, ok := chain.Restore(); ok && link.From == position.StreamID {
			return link.RestoredThrough + 1, nil
		}
	}
	return status.LastSequence + 1, nil
}

// restart takes the reader's reset to from under identity, after a restore seen while the owner
// runs. Under a new identity it forgets each key's position, which no write of the new identity is
// weighed against; under the same one it keeps them, so a write it reads again counts nothing
// twice. Weighed goes back to 0, so the next checkpoint names the reader's new position.
func (p *PositionReader) restart(identity string, from uint64, replaced bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.identity, p.at, p.weighed = identity, from-1, 0
	if replaced {
		clear(p.position)
	}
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
		sameMailbox := next.MailboxStreamID == before.MailboxStreamID
		var readBefore, mailboxBefore uint64
		if sameMailbox {
			mailboxBefore = before.MailboxSeq
			if next.RegistrationSeq == before.RegistrationSeq && next.RegistrationStream == before.RegistrationStream {
				readBefore = before.ReadSeq
			}
		}
		if next.ReadSeq > readBefore || next.MailboxSeq > mailboxBefore {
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
	return ReaderPosition{StreamID: p.identity, Seq: p.at}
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
