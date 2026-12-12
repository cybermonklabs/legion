// Package held stores deliveries whose envelopes were refused for good. A live
// key is created once, before the durable delivery is acknowledged. Listings use
// the stream's subject index and leader message gets, never a watch or direct get.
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
	scan          [2]uint64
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

// walk is consumer-free and bounded by one STREAM.INFO page and one decoded
// record. Admin and timer walks share bus pagination, but no scan lock.
func (s *Store) walk(ctx context.Context, visit func(string) error) error {
	state, err := s.kv.ReadStreamState(ctx)
	if err != nil {
		return err
	}
	for _, route := range delivery.Routes() {
		if err := s.kv.VisitStoredKeys(ctx, string(route)+".>", state.LastSeq, func(key string) error {
			if _, valid := s.readable(key); !valid {
				return nil
			}
			return visit(key)
		}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Visit reads and visits one complete record at a time without populating the
// scheduling index or holding its refresh lock. A callback error ends the walk
// before any subsequent record or page read.
func (s *Store) Visit(ctx context.Context, visit func(Record) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.walk(ctx, func(key string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		r, err := s.read(ctx, key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return visit(r.Record)
	})
}

// List returns a complete-record slice for tests and slice callers; the admin
// adapter streams records through Visit instead. Its transient result does not
// populate the index or hold its refresh lock.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	var records []storedRecord
	err := s.walk(ctx, func(key string) error {
		r, err := s.read(ctx, key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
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

type refreshKey struct {
	key string
	id  identity
}

// refreshRoute updates slots in place. Bounded shard epochs reject stale local
// reads without retaining deleted identities. EVERY failed/cancelled exit
// discards this route's unverifiable hints; retry data stays in KV. Fixed claims
// survive the discard and prevent a following scan enqueueing them twice.
func (s *Store) refreshRoute(ctx context.Context, route uint8) (err error) {
	s.scanMu[route-1].Lock()
	defer s.scanMu[route-1].Unlock()
	s.mu.Lock()
	s.scan[route-1]++
	scan := s.scan[route-1]
	s.mu.Unlock()
	defer func() {
		if err != nil {
			s.mu.Lock()
			for shard := (int(route) - 1) * 256; shard < int(route)*256; shard++ {
				s.index.live -= s.index.shards[shard].live
				s.index.shards[shard] = indexShard{}
			}
			s.index.heaps[route-1] = nil
			s.index.counts[route-1] = [len(reasonNames)]int64{}
			s.mu.Unlock()
		}
		s.notify(route)
	}()
	state, err := s.kv.ReadStreamState(ctx)
	if err != nil {
		return err
	}
	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	keys := make(chan refreshKey)
	var (
		errMu    sync.Mutex
		firstErr error
	)
	recordErr := func(e error) {
		if e == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
		cancel()
	}
	var workers sync.WaitGroup
	for range s.refreshReadLimit() {
		workers.Go(func() {
			for item := range keys {
				shard := item.id.shard()
				for attempt := 0; ; attempt++ {
					if scanCtx.Err() != nil {
						return
					}
					if attempt > 0 {
						// Begin the reread after the local write in flight in this shard,
						// which writes another key, so it does not spin against an odd epoch.
						s.writes[shard].Lock()
						s.writes[shard].Unlock()
					}
					s.mu.Lock()
					epoch := s.epoch[shard]
					var revision uint64
					if h, live := s.index.find(item.id); live {
						revision = s.index.entry(h).revision
					}
					s.mu.Unlock()
					r, readErr := s.read(scanCtx, item.key)
					if readErr != nil && !errors.Is(readErr, nats.ErrKeyNotFound) {
						recordErr(readErr)
						return
					}
					if err := scanCtx.Err(); err != nil {
						recordErr(err)
						return
					}
					s.mu.Lock()
					changed, settled := false, true
					if epoch == s.epoch[shard] && epoch%2 == 0 {
						if readErr == nil {
							changed = s.index.put(s.entry(r))
						} else if h, live := s.index.find(item.id); live && s.index.entry(h).revision > revision {
							// Preparation can observe a successor without a local write
							// changing the shard epoch. The older absence cannot erase it.
							s.index.entry(h).seen = scan
						} else {
							changed = s.index.erase(item.id)
							// Advance the even shard epoch on every accepted absence so a
							// paused read that began before this tombstone cannot reinsert
							// a deleted record.
							s.epoch[shard] += 2
						}
					} else if h, ok := s.index.find(item.id); ok {
						// Preserve a racing local writer's existing hint, but never
						// resurrect a missing one from this read.
						s.index.entry(h).seen = scan
					} else {
						// Nothing indexed this key. A local write of it, still in flight,
						// indexes or removes it itself. Otherwise another key's accepted
						// absence or a write of another key moved this shard's epoch during
						// the read: read it again, since a read that begins after the move
						// cannot return a record the move deleted, and dropping the key
						// would leave a live record unscheduled until the next scan.
						settled = s.epoch[shard]%2 != 0 && s.writing[shard] == item.id
					}
					s.mu.Unlock()
					if changed {
						s.notify(route)
					}
					if settled {
						break
					}
				}
			}
		})
	}
	visitErr := s.kv.VisitStoredKeys(scanCtx, string(routeName(route))+".>", state.LastSeq, func(key string) error {
		id, valid := s.readable(key)
		if !valid {
			return nil
		}
		select {
		case keys <- refreshKey{key: key, id: id}:
			return nil
		case <-scanCtx.Done():
			return scanCtx.Err()
		}
	})
	if visitErr != nil {
		recordErr(visitErr)
	}
	close(keys)
	workers.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Reconcile one shard per lock acquisition. Backshift deletion keeps the
	// current slot worth inspecting; only a shrinking rehash restarts it.
	for shard := (int(route) - 1) * 256; shard < int(route)*256; shard++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		for slot := 0; slot < len(s.index.shards[shard].slots); {
			e := s.index.shards[shard].slots[slot]
			if e.id.route != 0 && e.seen != scan {
				capacity := len(s.index.shards[shard].slots)
				s.index.erase(e.id)
				if len(s.index.shards[shard].slots) != capacity {
					slot = 0
				}
			} else {
				slot++
			}
		}
		s.mu.Unlock()
	}
	return ctx.Err()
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
