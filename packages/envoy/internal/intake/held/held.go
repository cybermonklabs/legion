// Package held stores deliveries whose envelopes were refused for good. A live
// key is created once, before the durable delivery is acknowledged. Admin
// listings use the stream's subject index and the refresh scan an enumeration
// of the stream's messages, both read from its leader, never a watch or direct
// get.
package held

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Key is the validated receipt's route and token, the same as its message id.
func Key(identity delivery.Identity) string { return delivery.MessageID(identity) }

// readable limits reads to route prefixes and valid route-aware receipt tokens.
// The reclaim fence is not a held-record key and is never logged as an invalid token.
func (s *Store) readable(key string) (identity, bool) {
	if id, valid := identify(key); valid {
		return id, true
	}
	route, _, ok := strings.Cut(key, ".")
	if ok && routeNumber(delivery.Route(route)) != 0 {
		s.logger.Error("intake held skipped a key whose token is not a valid 32-byte receipt token for its route", "key", key)
	}
	return identity{}, false
}

const (
	MaxBackoff = time.Hour
	// RefreshReadsPerRoute bounds the concurrent leader reads a route's refresh
	// scan keeps in flight at one time.
	RefreshReadsPerRoute = 16
	LeaseName            = "held"
	LeaseTerm            = time.Minute
	HeldMetric           = "envoy_intake_held_deliveries"
	RetryLagMetric       = "envoy_intake_held_retry_lag_seconds"
	RetryLateLine        = "held retry late"
	RetryLateThreshold   = time.Minute

	ReasonRefused        = "refused"
	ReasonPublishDenied  = "publish_denied"
	ReasonTooLarge       = "too_large"
	ReasonInvalidSubject = "invalid_subject"
)

var reasonNames = [...]string{ReasonRefused, ReasonPublishDenied, ReasonTooLarge, ReasonInvalidSubject}

func reasonClass(reason string) uint8 {
	for i, name := range reasonNames {
		if reason == name {
			return uint8(i)
		}
	}
	// Original reasons remain exact in gob/admin/log reads, not in an
	// unbounded string/metric-label intern table inside the scheduling index.
	return 0
}

// Record is also the admin listing's public shape. An object-backed delivery
// names its object rather than copying that body into the bounded KV value.
type Record struct {
	Delivery delivery.Delivery `json:"delivery"`
	Reason   string            `json:"reason"`
	Tries    int               `json:"tries"`
	NextTry  time.Time         `json:"next_try"`
}

// Backoff starts at a second and doubles independently for each held record.
func Backoff(tries int) time.Duration {
	if tries >= 12 {
		return MaxBackoff
	}
	return min(time.Second<<max(tries, 0), MaxBackoff)
}

// Full data exists only on a reader's stack or in a fixed running attempt. Its
// revision is captured BEFORE publication and is the write fence.
type storedRecord struct {
	Record
	revision uint64
	key      string
}

// deliveryLabel identifies a validated held record in logs without inventing a
// sender: supplied IDs stay intact, and empty-sender receipts use their token.
func (r storedRecord) deliveryLabel() string {
	if r.Delivery.SenderID != "" {
		return r.Delivery.SenderID
	}
	if _, token, ok := strings.Cut(r.key, "."); ok {
		return token
	}
	return ""
}

type claim struct {
	id     identity
	due    exactTime
	owner  uint64
	serial uint64
	state  uint8
}

// Store owns one compact index. mu protects index/claims/epochs, never I/O.
// writes serializes local mutations of a shard, separately per route. An odd
// epoch denotes an in-progress mutation, and writing names the key it writes;
// a scan read spanning any mutation of its shard cannot resurrect an older
// record, even after local deletion.
// There is no deleted-key/change journal to grow during failed scans.
type Store struct {
	kv            bus.KeyValue
	clock         clock.Clock
	logger        *slog.Logger
	scanMu        [2]sync.Mutex
	mu            sync.Mutex
	index         heldIndex
	writes        [indexShards]sync.Mutex
	epoch         [indexShards]uint64
	writing       [indexShards]identity
	scan          [2]uint32
	owner, serial uint64
	claims        [2][ConcurrentTriesPerRoute]claim
	wake          [2]chan struct{}
	// Test support assigns these before a scan. Only sizes reach afterDecode,
	// never payloads or population snapshots; production leaves both zero/nil.
	refreshReads int
	afterDecode  func(encoded, materialized uint64)
}

func (s *Store) refreshReadLimit() int {
	if s.refreshReads > 0 {
		return s.refreshReads
	}
	return RefreshReadsPerRoute
}

// OpenOption configures a held store before any reader starts.
type OpenOption func(*Store)

// WithLogger sets the logger for a reader's ERROR lines: a skipped key whose
// held-record token is invalid, and a refused corrupt held record.
func WithLogger(logger *slog.Logger) OpenOption {
	return func(s *Store) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// Open takes a bucket already opened on a bus client with
// bus.WithStreamMessageReads. Create's delete-marker read then uses STREAM.MSG.GET
// even when the bucket has AllowDirect enabled.
func Open(kv bus.KeyValue, clk clock.Clock, options ...OpenOption) (*Store, error) {
	if !kv.Opened() || kv.Bucket() != bus.IntakeHeldBucket {
		return nil, errors.New("intake held: the held bucket is required")
	}
	if clk == nil {
		clk = clock.Real()
	}
	s := &Store{kv: kv, clock: clk, logger: slog.Default(), wake: [2]chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1)}}
	for _, option := range options {
		option(s)
	}
	return s, nil
}

// encode keeps arbitrary sender-id bytes intact. JSON strings would silently
// replace invalid UTF-8, changing both the retry's identity and its key.
func encode(r Record) ([]byte, error) {
	var b bytes.Buffer
	err := gob.NewEncoder(&b).Encode(r)
	return b.Bytes(), err
}
func decode(data []byte) (Record, error) {
	var r Record
	err := gob.NewDecoder(bytes.NewReader(data)).Decode(&r)
	return r, err
}

func (s *Store) notify(route uint8) {
	select {
	case s.wake[route-1] <- struct{}{}:
	default:
	}
}
func (s *Store) beginWrite(id identity) {
	s.writes[id.shard()].Lock()
	s.mu.Lock()
	s.epoch[id.shard()]++
	s.writing[id.shard()] = id
	s.mu.Unlock()
}
func (s *Store) endWrite(id identity) {
	s.mu.Lock()
	s.epoch[id.shard()]++
	s.writing[id.shard()] = identity{}
	s.mu.Unlock()
	s.writes[id.shard()].Unlock()
	s.notify(id.route)
}
func (s *Store) entry(r storedRecord) indexEntry {
	id, _ := identify(r.key)
	e := indexEntry{id: id, due: exact(r.NextTry), revision: r.revision, reason: reasonClass(r.Reason), seen: s.scan[id.route-1]}
	for _, c := range s.claims[id.route-1] {
		if c.owner != 0 && c.id == id {
			e.state = c.state
			break
		}
	}
	return e
}
func (s *Store) remember(r storedRecord) {
	s.mu.Lock()
	s.index.put(s.entry(r))
	s.mu.Unlock()
}

// checkRecord accepts only metadata the processor's writer stores for a
// delivery the receiver's Delivery.Message accepts: key's receipt identity, an
// attempt subject token, a received time, and an inline body of its size or a
// bodyless object named for the identity, digest and attempt. It validates no
// payload content; payload decoding remains the replay path's job.
func checkRecord(d delivery.Delivery, key string) error {
	receipt, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
	if err != nil {
		return fmt.Errorf("record identity is invalid: %w", err)
	}
	// Key(receipt) is <route>.<token>, and no route holds a dot. Compare the
	// parts in place rather than build the key on every leader read.
	if route, token, ok := strings.Cut(key, "."); !ok || route != string(receipt.Route()) || token != receipt.Token() {
		return errors.New("record identity does not match its key")
	}
	if !attemptToken(d.Attempt) {
		return errors.New("record attempt is not a subject token of 1 to 22 bytes")
	}
	if d.Received.IsZero() {
		return errors.New("record has no received time")
	}
	if d.Object == "" {
		if d.Size != int64(len(d.Body)) || d.Size > delivery.InlineLimit {
			return errors.New("record inline size does not match its body")
		}
		return nil
	}
	if d.Size <= delivery.InlineLimit || len(d.Body) != 0 {
		return errors.New("record object must be bodyless and larger than the inline limit")
	}
	// With the key matched, delivery.ObjectName(receipt, d.Attempt) is
	// key + "." + d.Digest + "." + d.Attempt. Compare those parts in place
	// rather than allocate the name on every leader read.
	o, k, n := d.Object, len(key), len(key)+1+len(d.Digest)
	if len(o) != n+1+len(d.Attempt) || o[:k] != key || o[k] != '.' || o[k+1:n] != d.Digest || o[n] != '.' || o[n+1:] != d.Attempt {
		return errors.New("record object does not match its identity, digest and attempt")
	}
	return nil
}

// attemptToken is the attempt rule of delivery.Delivery's check, which the
// receiver's package keeps unexported: 1 to bodies.MaxAttemptID bytes of
// printable ASCII but for the subject separator and the wildcards.
func attemptToken(s string) bool {
	if s == "" || len(s) > bodies.MaxAttemptID {
		return false
	}
	for i := range len(s) {
		if c := s[i]; c <= ' ' || c >= 0x7f || c == '.' || c == '*' || c == '>' {
			return false
		}
	}
	return true
}

// decodeRecord decodes key's stored value and accepts it only when checkRecord
// does. Each caller adds its own logging and error context.
func decodeRecord(key string, data []byte) (Record, error) {
	r, err := decode(data)
	if err != nil {
		return Record{}, err
	}
	if err := checkRecord(r.Delivery, key); err != nil {
		return Record{}, err
	}
	return r, nil
}

// readRecord is decodeRecord for the store's readers. A corrupt record is an
// error logged at ERROR, never absence: it stays in KV and authorizes nothing.
func (s *Store) readRecord(key string, data []byte) (Record, error) {
	r, err := decodeRecord(key, data)
	if err != nil {
		s.logger.Error("intake held record invalid", "key", key, "error", err)
		return Record{}, fmt.Errorf("intake held: record %s: %w", key, err)
	}
	return r, nil
}

// Hold waits for Create's answer. A refused Create of a live key is an existing
// hold, not another write; a deleted key is created over its marker's revision.
func (s *Store) Hold(ctx context.Context, d delivery.Delivery, reason string) (bool, error) {
	receipt, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
	if err != nil {
		return false, fmt.Errorf("intake held: %w", err)
	}
	key := Key(receipt)
	id, ok := identify(key)
	if !ok {
		return false, fmt.Errorf("intake held: invalid receipt key %q", key)
	}
	if d.Object != "" {
		d.Body = nil
	}
	r := Record{Delivery: d, Reason: reason, NextTry: s.clock.Now().Add(Backoff(0))}
	data, err := encode(r)
	if err != nil {
		return false, err
	}
	s.beginWrite(id)
	defer s.endWrite(id)
	revision, _, err := bus.Bounded(ctx, s.kv.Conn(), func() (uint64, error) { return s.kv.Create(key, data) })
	if errors.Is(err, nats.ErrKeyExists) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.remember(storedRecord{Record: r, revision: revision, key: key})
	return true, nil
}

func (s *Store) read(ctx context.Context, key string) (storedRecord, error) {
	entry, err := s.kv.GetFromLeader(ctx, key)
	if err != nil {
		return storedRecord{}, err
	}
	return s.decodeEntry(key, entry)
}

// decodeEntry is entry, a writer's put of key read from the leader, as the
// record it stores at the revision it is stored at. Revision is read only once
// the record is validated: the memory proofs' read hooks take that read as the
// read's decoded point.
func (s *Store) decodeEntry(key string, entry nats.KeyValueEntry) (storedRecord, error) {
	r, err := s.readRecord(key, entry.Value())
	if err != nil {
		return storedRecord{}, err
	}
	if s.afterDecode != nil {
		s.afterDecode(uint64(len(entry.Value())), materializedBytes(r))
		// Paused-decode calibration includes the actual complete encoded
		// leader response as well as the decoded record.
		runtime.KeepAlive(entry)
	}
	return storedRecord{Record: r, revision: entry.Revision(), key: key}, nil
}

// walk is consumer-free and bounded by one leader message and one decoded
// record at a time. Admin walks read sequentially from the stream leader
// through NextFromLeader and take no scan lock.
func (s *Store) walk(ctx context.Context, visit func(storedRecord) error) error {
	state, err := s.kv.ReadStreamState(ctx)
	if err != nil {
		return err
	}
	for _, route := range delivery.Routes() {
		filter := string(route) + ".>"
		for seq := state.FirstSeq; seq <= state.LastSeq; {
			if err := ctx.Err(); err != nil {
				return err
			}
			entry, err := s.kv.NextFromLeader(ctx, filter, seq)
			if errors.Is(err, nats.ErrKeyNotFound) {
				break
			}
			if err != nil {
				return err
			}
			if entry.Revision() > state.LastSeq {
				break
			}
			seq = entry.Revision() + 1
			key := entry.Key()
			if _, valid := s.readable(key); !valid {
				continue
			}
			if entry.Operation() != nats.KeyValuePut || bus.IsServerWritten(entry) {
				continue
			}
			r, err := s.decodeEntry(key, entry)
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := visit(r); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// Visit reads and visits one complete record at a time without populating the
// scheduling index or holding its refresh lock. A callback error ends the walk
// before any subsequent record read.
func (s *Store) Visit(ctx context.Context, visit func(Record) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.walk(ctx, func(r storedRecord) error {
		return visit(r.Record)
	})
}

// List returns a complete-record slice for tests and slice callers; the admin
// adapter streams records through Visit instead. Its transient result does not
// populate the index or hold its refresh lock.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	var records []storedRecord
	err := s.walk(ctx, func(r storedRecord) error {
		records = append(records, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(records, func(i, j int) bool {
		if !records[i].NextTry.Equal(records[j].NextTry) {
			return records[i].NextTry.Before(records[j].NextTry)
		}
		return records[i].key < records[j].key
	})
	public := make([]Record, len(records))
	for i := range records {
		public[i] = records[i].Record
	}
	return public, nil
}

// refreshScan is one scan of a route (refreshRoute): the route, the scan's
// number, which every index entry the scan settles is stamped with, and the
// filter of the route's keys.
type refreshScan struct {
	s      *Store
	route  uint8
	scan   uint32
	filter string
}

func (s *Store) nextScan(route uint8) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scan[route-1]++
	if s.scan[route-1] == 0 {
		// Reusing a scan number must not make an ancient stamp look current.
		for idx := range s.index.liveByRoute[route-1] {
			s.index.entry(slabHandle(route-1, idx)).seen = 0
		}
		s.scan[route-1] = 1
	}
	return s.scan[route-1]
}

// routeRead is one leader read of a scan: the message it answered, nil where
// the route holds none at or after the sequence read, and the route's shard
// epochs as they stood before the read began. A read's key is known only from
// its answer, so the epoch of every shard the answer can fall in is taken.
type routeRead struct {
	entry  nats.KeyValueEntry
	epochs [256]uint64
}

// settlement is what one leader read of a key did to the index (Store.settle).
type settlement uint8

const (
	// readAgain is a read a mutation of its key's shard voided, of a key
	// nothing indexes.
	readAgain settlement = iota
	// settled is a read the index took: the index holds the read's record or a
	// newer one for the scan, or a local write of the key in flight indexes or
	// removes it itself.
	settled
	// absent is a read whose absence the index accepted: the key is erased and
	// its shard's epoch advanced by two.
	absent
)

// refreshRoute rebuilds route's scheduling hints from one complete enumeration
// of its messages, each read from the stream's leader (bus.NextFromLeader), and
// updates slots in place. Bounded shard epochs reject stale reads without
// retaining deleted identities. EVERY failed/cancelled exit discards this
// route's unverifiable hints; retry data stays in KV. Fixed claims survive the
// discard and prevent a following scan enqueueing them twice.
//
// The scan first reads the route's first message at or after the stream's
// first sequence, which the server finds in its subject index, so a route that
// holds nothing costs one read, and then walks the sequences from that message
// to the stream's last sequence at the scan's start. A write during the walk
// stores its message past that sequence, and a key it moves leaves its old
// sequence, perhaps before the walk reaches it, so the scan reads the stream's
// state again, fails where the stream was created again meanwhile, and walks
// the sequences written since. A key moved again during that tail is in
// neither walk, so an entry the scan did not visit is read from the leader
// before it is erased (reconcile).
func (s *Store) refreshRoute(ctx context.Context, route uint8) (err error) {
	s.scanMu[route-1].Lock()
	defer s.scanMu[route-1].Unlock()
	scan := s.nextScan(route)
	defer func() {
		if err != nil {
			s.mu.Lock()
			for shard := (int(route) - 1) * 256; shard < int(route)*256; shard++ {
				s.index.live -= s.index.shards[shard].live
				s.index.shards[shard] = indexShard{}
			}
			s.index.slabs[route-1] = nil
			s.index.liveByRoute[route-1] = 0
			s.index.heaps[route-1] = nil
			s.index.counts[route-1] = [len(reasonNames)]int64{}
			s.mu.Unlock()
		}
		s.notify(route)
	}()
	before, err := s.kv.ReadStreamState(ctx)
	if err != nil {
		return err
	}
	r := &refreshScan{s: s, route: route, scan: scan, filter: string(routeName(route)) + ".>"}
	var head routeRead
	if err := r.next(ctx, &head, before.FirstSeq); err != nil {
		return err
	}
	if head.entry != nil && head.entry.Revision() <= before.LastSeq {
		if err := r.walk(ctx, head.entry.Revision(), before.LastSeq, &head); err != nil {
			return err
		}
	}
	after, err := s.kv.ReadStreamState(ctx)
	if err != nil {
		return err
	}
	if !after.Created.Equal(before.Created) {
		return fmt.Errorf("intake held: the held bucket's stream was created again during the %s scan, so the scan read two streams", routeName(route))
	}
	if after.LastSeq > before.LastSeq {
		if err := r.walk(ctx, before.LastSeq+1, after.LastSeq, nil); err != nil {
			return err
		}
	}
	if err := r.reconcile(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

// walk applies every message of the route at a sequence in [lo, hi], on up to
// refreshReadLimit workers. The range is cut into at most four chunks for each
// worker, so a dense route keeps every worker reading while each takes the
// next chunk as it finishes one. A read past its chunk's end answers the
// route's next message, so no chunk between holds a message of the route: the
// reader takes over the chunk that message is in where no worker has claimed it
// yet, and nobody reads the chunks it passed over (chunkCursor). The stream
// stores every new message past hi, so a chunk seen empty stays empty. head,
// when not nil, is the message at lo, already read; the worker that takes the
// first chunk applies it rather than reading it again.
func (r *refreshScan) walk(ctx context.Context, lo, hi uint64, head *routeRead) error {
	workers := uint64(r.s.refreshReadLimit())
	// Cap chunk size at 32 sequences so a stream whose prefix holds deleted-key
	// markers still splits a small live tail across all refresh workers;
	// chunkCursor.claimAt skips empty spans in one atomic step.
	size := min((hi-lo+4*workers)/(4*workers), uint64(32))
	chunks := &chunkCursor{count: (hi - lo + size) / size}
	return pool(ctx, int(min(workers, chunks.count)), func(ctx context.Context) error {
		var read routeRead
		for {
			k, ok := chunks.claim()
			if !ok {
				return nil
			}
			seq, end := lo+k*size, min(lo+(k+1)*size-1, hi)
			if k == 0 && head != nil {
				if err := r.apply(ctx, head); err != nil {
					return err
				}
				seq++
			}
			for seq <= end {
				if err := r.next(ctx, &read, seq); err != nil {
					return err
				}
				if read.entry == nil || read.entry.Revision() > hi {
					chunks.close()
					return nil
				}
				revision := read.entry.Revision()
				if revision > end {
					k = (revision - lo) / size
					if !chunks.claimAt(k) {
						break
					}
					end = min(lo+(k+1)*size-1, hi)
				}
				if err := r.apply(ctx, &read); err != nil {
					return err
				}
				seq = revision + 1
			}
		}
	})
}

// chunkCursor hands a walk's chunks to its workers, first to last: next is the
// first chunk no worker has claimed, and count how many the walk has.
type chunkCursor struct {
	next  atomic.Uint64
	count uint64
}

// claim takes the next chunk no worker has claimed, and reports false once none
// remains.
func (c *chunkCursor) claim() (uint64, bool) {
	k := c.next.Add(1) - 1
	return k, k < c.count
}

// claimAt takes chunk k for a worker whose read from an earlier chunk answered
// a message in it, passing over the unclaimed chunks before k, which hold no
// message of the route. It reports false where k is claimed already, by a
// worker that reads the message itself.
func (c *chunkCursor) claimAt(k uint64) bool {
	for {
		n := c.next.Load()
		if k < n {
			return false
		}
		if c.next.CompareAndSwap(n, k+1) {
			return true
		}
	}
}

// close passes over every chunk no worker has claimed, for a worker whose read
// found no message of the route from its chunk to the walk's end.
func (c *chunkCursor) close() {
	for {
		n := c.next.Load()
		if n >= c.count || c.next.CompareAndSwap(n, c.count) {
			return
		}
	}
}

// pool runs work on n goroutines and answers the first error any returns, which
// cancels the context the others run under. It returns once every one has.
func pool(ctx context.Context, n int, work func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu      sync.Mutex
		first   error
		workers sync.WaitGroup
	)
	for range n {
		workers.Go(func() {
			if err := work(ctx); err != nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
				cancel()
			}
		})
	}
	workers.Wait()
	return first
}

// next reads into read the route's first message at or after seq from the
// leader, the route's shard epochs taken first (apply). read.entry is nil where
// the route holds none. An answer below seq would walk the route backwards, so
// it fails the scan.
func (r *refreshScan) next(ctx context.Context, read *routeRead, seq uint64) error {
	first := (int(r.route) - 1) * 256
	r.s.mu.Lock()
	copy(read.epochs[:], r.s.epoch[first:first+256])
	r.s.mu.Unlock()
	read.entry = nil
	entry, err := r.s.kv.NextFromLeader(ctx, r.filter, seq)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if entry.Revision() < seq {
		return fmt.Errorf("intake held: the leader answered sequence %d to a read of the %s keys at or after %d", entry.Revision(), routeName(r.route), seq)
	}
	read.entry = entry
	return nil
}

// apply settles read's answer in the index (settle): a writer's put is its
// record, and a delete or purge marker, or a put the server wrote, is its key's
// absence at the message's sequence. A key that names no held record is passed
// over, and a record that does not validate fails the scan and stays in KV. An
// answer a mutation of its shard voided since read's epochs were taken is read
// again by its key (reread).
func (r *refreshScan) apply(ctx context.Context, read *routeRead) error {
	key := read.entry.Key()
	id, valid := r.s.readable(key)
	if !valid {
		return nil
	}
	var record storedRecord
	live := read.entry.Operation() == nats.KeyValuePut && !bus.IsServerWritten(read.entry)
	if live {
		var err error
		if record, err = r.s.decodeEntry(key, read.entry); err != nil {
			return err
		}
	}
	r.s.mu.Lock()
	changed, outcome := r.s.settle(id, read.epochs[id.shard()%256], r.scan, record, live, read.entry.Revision())
	r.s.mu.Unlock()
	if changed {
		r.s.notify(r.route)
	}
	if outcome != readAgain {
		return nil
	}
	_, err := r.s.reread(ctx, r.scan, id)
	return err
}

// reconcile settles every entry of the route's index the scan did not visit:
// one whose key the route no longer holds, or one a write moved past both
// walks. Each is read from the leader before it is erased (reread), so a live
// record the walks missed keeps its hint. Each worker settles one shard at a
// time.
func (r *refreshScan) reconcile(ctx context.Context) error {
	var shards atomic.Uint64
	first := (int(r.route) - 1) * 256
	return pool(ctx, r.s.refreshReadLimit(), func(ctx context.Context) error {
		for {
			k := shards.Add(1) - 1
			if k >= 256 {
				return nil
			}
			if err := r.reconcileShard(ctx, first+int(k)); err != nil {
				return err
			}
		}
	})
}

// reconcileShard is reconcile's settling of shard, one entry at a time with mu
// released for its read. The scan of the slots goes on past an entry its read
// kept and stays at the slot of one it erased, which the erase's backshift may
// fill with a later entry. It starts over where the slots moved in a way it
// cannot follow: an erase it did not make, which advanced the shard's epoch, or
// a resize.
func (r *refreshScan) reconcileShard(ctx context.Context, shard int) error {
	s := r.s
	for slot := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		slots := s.index.shards[shard].slots
		for slot < len(slots) && (slots[slot] == 0 || s.index.entry(slots[slot]).seen == r.scan) {
			slot++
		}
		if slot >= len(slots) {
			s.mu.Unlock()
			return nil
		}
		id, epoch, capacity := s.index.entry(slots[slot]).id, s.epoch[shard], len(slots)
		s.mu.Unlock()
		outcome, err := s.reread(ctx, r.scan, id)
		if err != nil {
			return err
		}
		if outcome == absent {
			epoch += 2
		}
		s.mu.Lock()
		switch {
		case s.epoch[shard] != epoch || len(s.index.shards[shard].slots) != capacity:
			slot = 0
		case outcome != absent:
			slot++
		}
		s.mu.Unlock()
	}
}

// reread reads id's key from the leader until a read settles in the index
// (settle): a key whose scan read a mutation of its shard voided, or an entry
// the scan did not visit. Each read begins after the local write in flight in
// the shard, so it does not spin against that write's odd epoch.
func (s *Store) reread(ctx context.Context, scan uint32, id identity) (settlement, error) {
	key, shard := id.key(), id.shard()
	for {
		s.writes[shard].Lock()
		s.writes[shard].Unlock()
		s.mu.Lock()
		epoch := s.epoch[shard]
		var floor uint64
		if h, ok := s.index.find(id); ok {
			floor = s.index.entry(h).revision
		}
		s.mu.Unlock()
		r, err := s.read(ctx, key)
		live := err == nil
		if !live && !errors.Is(err, nats.ErrKeyNotFound) {
			return readAgain, err
		}
		if err := ctx.Err(); err != nil {
			return readAgain, err
		}
		s.mu.Lock()
		changed, outcome := s.settle(id, epoch, scan, r, live, floor)
		s.mu.Unlock()
		if changed {
			s.notify(id.route)
		}
		if outcome != readAgain {
			return outcome, nil
		}
	}
}

// settle applies one leader read of id to the index for scan, under mu: r
// where live, and otherwise the key's absence, which erases no revision above
// floor, a marker's own sequence or the revision the index held as the read
// began. Preparation can install a successor without a local write changing
// the shard epoch, and an older absence cannot erase it. epoch is the shard's
// epoch as the read began. A read that spans a local mutation or an accepted
// absence of its shard never installs a record: it marks the key's entry,
// which the mutation left current, and otherwise asks for the key to be read
// again, unless the mutation in flight is the key's own, which indexes or
// removes it itself. A read that begins after the move cannot return a record
// the move deleted, and dropping the key would leave a live record unscheduled
// until the next scan.
func (s *Store) settle(id identity, epoch uint64, scan uint32, r storedRecord, live bool, floor uint64) (bool, settlement) {
	shard := id.shard()
	if epoch == s.epoch[shard] && epoch%2 == 0 {
		if live {
			return s.index.put(s.entry(r)), settled
		}
		if h, ok := s.index.find(id); ok && s.index.entry(h).revision > floor {
			s.index.entry(h).seen = scan
			return false, settled
		}
		changed := s.index.erase(id)
		// Advance the even shard epoch on every accepted absence so a paused
		// read that began before this tombstone cannot reinsert a deleted record.
		s.epoch[shard] += 2
		return changed, absent
	}
	if h, ok := s.index.find(id); ok {
		s.index.entry(h).seen = scan
		return false, settled
	}
	if s.epoch[shard]%2 != 0 && s.writing[shard] == id {
		return false, settled
	}
	return false, readAgain
}

func (s *Store) retry(ctx context.Context, r storedRecord) error {
	id, _ := identify(r.key)
	s.beginWrite(id)
	defer s.endWrite(id)
	r.Tries++
	r.NextTry = s.clock.Now().Add(Backoff(r.Tries))
	data, err := encode(r.Record)
	if err != nil {
		return err
	}
	revision, _, err := bus.Bounded(ctx, s.kv.Conn(), func() (uint64, error) { return s.kv.Update(r.key, data, r.revision) })
	if err != nil {
		return err
	}
	r.revision = revision
	s.remember(r)
	return nil
}

func (s *Store) remove(ctx context.Context, key string, revision uint64) error {
	id, _ := identify(key)
	s.beginWrite(id)
	defer s.endWrite(id)
	_, _, err := bus.Bounded(ctx, s.kv.Conn(), func() (struct{}, error) { return struct{}{}, s.kv.DeleteExact(key, revision) })
	if err != nil {
		return err
	}
	s.mu.Lock()
	if h, ok := s.index.find(id); ok && s.index.entry(h).revision <= revision {
		s.index.erase(id)
	}
	s.mu.Unlock()
	return nil
}

// SetNextTry updates a held record's next try time by reading it from the
// bucket's leader and writing the updated record with compare-and-swap.
func (s *Store) SetNextTry(ctx context.Context, receipt delivery.Identity, nextTry time.Time) error {
	key := Key(receipt)
	id, ok := identify(key)
	if !ok {
		return fmt.Errorf("intake held: invalid receipt identity %q", key)
	}
	s.beginWrite(id)
	defer s.endWrite(id)
	r, err := s.read(ctx, key)
	if err != nil {
		return err
	}
	r.NextTry = nextTry
	data, err := encode(r.Record)
	if err != nil {
		return err
	}
	revision, _, err := bus.Bounded(ctx, s.kv.Conn(), func() (uint64, error) { return s.kv.Update(key, data, r.revision) })
	if err != nil {
		return err
	}
	r.revision = revision
	s.remember(r)
	return nil
}

func (s *Store) samples() []metrics.GaugeSample {
	s.mu.Lock()
	counts := s.index.counts
	s.mu.Unlock()
	var samples []metrics.GaugeSample
	for lane, route := range delivery.Routes() {
		for reason, n := range counts[lane] {
			if n != 0 {
				samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"route", string(route)}, {"reason", reasonNames[reason]}}, Value: n})
			}
		}
	}
	return samples
}
