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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Key is the delivery's route and sender token, the same as its message id.
func Key(route delivery.Route, senderID string) string { return delivery.MessageID(route, senderID) }

// readable limits held-record reads to the two route prefixes and their 32-byte lowercase
// hex sender tokens. Other keys, including the reclaim fence, are not held records.
func (s *Store) readable(key string) bool {
	route, token, ok := strings.Cut(key, ".")
	if !ok || (delivery.Route(route) != delivery.GitHub && delivery.Route(route) != delivery.Slack) {
		return false
	}
	valid := len(token) == 32
	for i := 0; valid && i < len(token); i++ {
		c := token[i]
		valid = '0' <= c && c <= '9' || 'a' <= c && c <= 'f'
	}
	if !valid {
		s.logger.Error("intake held skipped a key whose token is not 32 bytes of lowercase hex", "key", key)
	}
	return valid
}

const (
	MaxBackoff         = time.Hour
	LeaseName          = "held"
	LeaseTerm          = time.Minute
	HeldMetric         = "envoy_intake_held_deliveries"
	RetryLagMetric     = "envoy_intake_held_retry_lag_seconds"
	RetryLateLine      = "held retry late"
	RetryLateThreshold = time.Minute
)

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

type storedRecord struct {
	Record
	revision uint64
	key      string
}

// Store is the existing held bucket on the processor's one bus client. Its
// snapshot feeds the timer and gauge between the once-a-minute complete reads.
type Store struct {
	kv      bus.KeyValue
	clock   clock.Clock
	logger  *slog.Logger
	scanMu  sync.Mutex
	mu      sync.Mutex
	records map[string]storedRecord
	// changes includes tombstones until the next complete scan. A scan must
	// not undo a hold, retry or delete completed while its reads were running.
	version uint64
	changes map[string]uint64
	wake    chan struct{}
}

// OpenOption configures a held store before any reader starts.
type OpenOption func(*Store)

// WithLogger sets the logger used when a reader skips an invalid held-record token.
func WithLogger(logger *slog.Logger) OpenOption {
	return func(s *Store) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// Open takes a bucket already opened on a bus client with
// bus.WithStreamMessageReads. In particular, Create's delete-marker read then
// uses STREAM.MSG.GET even when the bucket has AllowDirect enabled.
func Open(kv bus.KeyValue, clk clock.Clock, options ...OpenOption) (*Store, error) {
	if !kv.Opened() || kv.Bucket() != bus.IntakeHeldBucket {
		return nil, errors.New("intake held: the held bucket is required")
	}
	if clk == nil {
		clk = clock.Real()
	}
	store := &Store{kv: kv, clock: clk, logger: slog.Default(), records: map[string]storedRecord{}, changes: map[string]uint64{}, wake: make(chan struct{}, 1)}
	for _, option := range options {
		option(store)
	}
	return store, nil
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

// Hold waits for Create's answer. A refused Create of a live key is an existing
// hold, not another write; a deleted key is created over its marker's revision.
func (s *Store) Hold(ctx context.Context, d delivery.Delivery, reason string) (bool, error) {
	if d.Object != "" {
		d.Body = nil
	}
	r := Record{Delivery: d, Reason: reason, NextTry: s.clock.Now().Add(Backoff(0))}
	data, err := encode(r)
	if err != nil {
		return false, err
	}
	key := Key(d.Route, d.SenderID)
	revision, _, err := bus.Bounded(ctx, s.kv.Conn(), func() (uint64, error) { return s.kv.Create(key, data) })
	if errors.Is(err, nats.ErrKeyExists) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.remember(key, storedRecord{Record: r, revision: revision})
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return true, nil
}

func (s *Store) remember(key string, r storedRecord) {
	r.key = key
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.records[key]; !ok || old.revision < r.revision {
		s.records[key] = r
		s.version++
		s.changes[key] = s.version
	}
}

// List reads all pages of the stream's subject index, then every valid route key from
// its leader. Invalid tokens are skipped and logged at ERROR naming the key. Delete
// markers are absent records. The fence is never read or logged as an invalid token.
// The admin adapter calls this same reader as the timer and gauge use.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	s.mu.Lock()
	version := s.version
	s.mu.Unlock()
	state, err := s.kv.ReadStreamState(ctx)
	if err != nil {
		return nil, err
	}
	found := map[string]storedRecord{}
	for _, route := range delivery.Routes() {
		keys, err := s.kv.StoredKeys(ctx, string(route)+".>", state.LastSeq)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			if !s.readable(key) {
				continue
			}
			entry, err := s.kv.GetFromLeader(ctx, key)
			if errors.Is(err, nats.ErrKeyNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			r, err := decode(entry.Value())
			if err != nil {
				return nil, fmt.Errorf("intake held: decode %s: %w", key, err)
			}
			if Key(r.Delivery.Route, r.Delivery.SenderID) != key {
				return nil, fmt.Errorf("intake held: record identity does not match %s", key)
			}
			found[key] = storedRecord{Record: r, revision: entry.Revision(), key: key}
		}
	}
	s.mu.Lock()
	// Keep local writes made after this scan began, including deletions. A
	// worker may finish while the listing still holds its older KV value.
	for key, r := range s.records {
		if other, ok := found[key]; (s.changes[key] > version || r.revision > state.LastSeq) && (!ok || r.revision > other.revision) {
			found[key] = r
		}
	}
	for key, changed := range s.changes {
		if changed > version {
			if _, live := s.records[key]; !live {
				delete(found, key)
			}
		} else {
			delete(s.changes, key)
		}
	}
	s.records = found
	records := s.snapshotLocked()
	s.mu.Unlock()
	return publicRecords(records), nil
}

func (s *Store) snapshot() []storedRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *Store) snapshotLocked() []storedRecord {
	records := make([]storedRecord, 0, len(s.records))
	for _, r := range s.records {
		records = append(records, r)
	}
	sort.Slice(records, func(i, j int) bool {
		if !records[i].NextTry.Equal(records[j].NextTry) {
			return records[i].NextTry.Before(records[j].NextTry)
		}
		return records[i].key < records[j].key
	})
	return records
}

func publicRecords(stored []storedRecord) []Record {
	records := make([]Record, len(stored))
	for i, r := range stored {
		records[i] = r.Record
	}
	return records
}

func (s *Store) retry(ctx context.Context, key string, r storedRecord) error {
	r.Tries++
	r.NextTry = s.clock.Now().Add(Backoff(r.Tries))
	data, err := encode(r.Record)
	if err != nil {
		return err
	}
	revision, _, err := bus.Bounded(ctx, s.kv.Conn(), func() (uint64, error) { return s.kv.Update(key, data, r.revision) })
	if err != nil {
		return err
	}
	r.revision = revision
	s.remember(key, r)
	return nil
}

func (s *Store) remove(ctx context.Context, key string, revision uint64) error {
	_, _, err := bus.Bounded(ctx, s.kv.Conn(), func() (struct{}, error) { return struct{}{}, s.kv.DeleteExact(key, revision) })
	if err != nil {
		return err
	}
	s.mu.Lock()
	if r, ok := s.records[key]; !ok || r.revision == revision {
		delete(s.records, key)
		s.version++
		s.changes[key] = s.version
	}
	s.mu.Unlock()
	return nil
}

// SetNextTry updates a held record's next try time by reading it from the
// bucket's leader and writing the updated record with compare-and-swap.
func (s *Store) SetNextTry(ctx context.Context, route delivery.Route, senderID string, nextTry time.Time) error {
	key := Key(route, senderID)
	entry, err := s.kv.GetFromLeader(ctx, key)
	if err != nil {
		return err
	}
	r, err := decode(entry.Value())
	if err != nil {
		return fmt.Errorf("intake held: decode %s: %w", key, err)
	}
	r.NextTry = nextTry
	data, err := encode(r)
	if err != nil {
		return err
	}
	revision, _, err := bus.Bounded(ctx, s.kv.Conn(), func() (uint64, error) { return s.kv.Update(key, data, entry.Revision()) })
	if err != nil {
		return err
	}
	s.remember(key, storedRecord{Record: r, revision: revision})
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

func (s *Store) current(key string) (storedRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.records[key]
	return r, ok
}

func (s *Store) samples() []metrics.GaugeSample {
	type labels struct{ route, reason string }
	counts := map[labels]int64{}
	s.mu.Lock()
	for _, r := range s.records {
		counts[labels{string(r.Delivery.Route), r.Reason}]++
	}
	s.mu.Unlock()
	samples := make([]metrics.GaugeSample, 0, len(counts))
	for label, n := range counts {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"route", label.route}, {"reason", label.reason}}, Value: n})
	}
	return samples
}
