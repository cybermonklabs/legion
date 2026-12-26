// Package markers collects acknowledged delete markers within one serving attempt.
package markers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	passPeriod = 60 * time.Second
	passLimit  = 30 * time.Second
	minimumAge = 100 * time.Second
	maximumAge = 220 * time.Second
)

// ErrHistoryChanged ends a collector whose observed stream history changed.
var ErrHistoryChanged = errors.New("markers: the serving attempt's stream history changed")

// Store supplies leader checkpoint reads, atomic checkpoint writes and bounded marker collection.
// The production implementation is jsstore.Bucket, bound to the same serving attempt.
type Store interface {
	Info(context.Context) (jsstore.BucketInfo, error)
	GetFromLeader(context.Context, string) (rolelease.Entry, error)
	Absent(context.Context, string) (bool, error)
	Apply(context.Context, rolelease.Batch) (rolelease.Applied, error)
	Scan(context.Context, uint64, uint64, func(jsstore.ScanEntry) error) (uint64, error)
	PurgeMarker(context.Context, string, uint64) error
}

var _ Store = (*jsstore.Bucket)(nil)

type acknowledgment struct {
	sequence uint64
	at       time.Time
}

// Collector owns the scan frontier and monotonic age evidence of exactly one serving attempt.
// A collector cannot be reused after its attempt ends, even for an identical restored stream.
type Collector struct {
	attempt     context.Context
	bucket      string
	generation  uint64
	key         string
	store       Store
	clock       clock.Clock
	counted     func(string)
	mu          sync.Mutex
	history     jsstore.BucketInfo
	frontier    uint64
	initialized bool
	ended       error
	records     [32]acknowledgment
	recordCount int
}

// New binds a collector to an existing bucket and one serving generation. counted, when nonnil,
// increments envoy_role_marker_collection_passes_total for the supplied bucket only on completion.
// The clock's Now must preserve monotonic elapsed time, as clock.Real does.
func New(attempt context.Context, bucketName string, generation uint64, store Store, timer clock.Clock, counted func(bucket string)) (*Collector, error) {
	if attempt == nil || store == nil || timer == nil {
		return nil, errors.New("markers: attempt, store and clock are required")
	}
	if bucketName != rolelease.LeaseBucket && bucketName != rolelease.SuccessionBucket {
		return nil, fmt.Errorf("markers: %q is not a role bucket", bucketName)
	}
	if generation == 0 || generation > rolelease.MaxCounter {
		return nil, errors.New("markers: a valid serving generation is required")
	}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindMarkerCheckpoint, Bucket: bucketName, Generation: generation})
	if bucketName == rolelease.SuccessionBucket {
		key, err = rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindMarkerCheckpoint, Bucket: bucketName})
	}
	if err != nil {
		return nil, err
	}
	c := &Collector{attempt: attempt, bucket: bucketName, generation: generation, key: key, store: store, clock: timer, counted: counted}
	context.AfterFunc(attempt, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.discard(attempt.Err())
	})
	return c, nil
}

// Run starts a pass immediately and then every 60 seconds. A failed pass is logged and retried
// on the next period. Cancellation or a changed history ends Run and invalidates its collector.
func (c *Collector) Run(ctx context.Context) error {
	ctx, cancel := c.withAttempt(ctx)
	defer cancel()
	ticks := clock.NewTicker(c.clock, passPeriod, true)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticks.C():
		}
		ticks.Took()
		_, err := c.Pass(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, ErrHistoryChanged) {
				return err
			}
			slog.WarnContext(ctx, "role marker collection pass incomplete", "bucket", c.bucket, "error", err)
		}
		ticks.Next()
	}
}

// Pass rewrites its checkpoint by CAS, ages only acknowledged writes on its own clock, scans
// through a qualifying bound and commits acknowledged progress within a 30-second limit.
// complete is false without a bound aged between 100 and 220 seconds or after any failed step.
func (c *Collector) Pass(ctx context.Context) (complete bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.active(ctx); err != nil {
		return false, err
	}
	ctx, stopAttempt := c.withAttempt(ctx)
	defer stopAttempt()
	ctx, cancel := c.clock.WithTimeout(ctx, passLimit)
	defer cancel()
	started := c.clock.Now()
	defer func() {
		if c.attempt.Err() != nil {
			c.discard(c.attempt.Err())
			complete, err = false, c.attempt.Err()
		}
	}()
	info, err := c.inspect(ctx)
	if err != nil {
		return false, err
	}
	read, prior, err := c.checkpoint(ctx)
	if err != nil {
		return false, err
	}
	if !c.initialized {
		c.frontier = max(info.FirstSequence, 1)
		if c.usable(prior, info) {
			c.frontier = prior.Frontier
		}
		c.initialized = true
	} else if c.usable(prior, info) {
		c.frontier = max(c.frontier, prior.Frontier)
	}
	next := c.current(c.frontier)
	if prior != nil {
		next = *prior
	}
	batch, err := c.batch(read, next, true)
	if err != nil {
		return false, err
	}
	sequence, err := c.write(ctx, batch)
	if err != nil {
		return false, err
	}
	bound, found := c.remember(acknowledgment{sequence: sequence, at: c.clock.Now()})
	if !found {
		return false, nil
	}
	if c.frontier < bound {
		from := c.frontier
		visited := from
		next, scanErr := c.store.Scan(ctx, from, bound, func(entry jsstore.ScanEntry) error {
			if err := c.active(ctx); err != nil {
				return err
			}
			if entry.Sequence < visited || entry.Sequence >= bound || entry.Sequence == math.MaxUint64 {
				return errors.New("markers: scan entry is outside its ordered bound")
			}
			visited = entry.Sequence + 1
			if !entry.Deleted || !c.deletable(entry.Key) {
				return nil
			}
			if err := c.store.PurgeMarker(ctx, entry.Key, entry.Sequence); err != nil {
				return err
			}
			c.frontier = entry.Sequence + 1
			if err := c.commit(ctx, c.frontier); err != nil {
				return err
			}
			return c.active(ctx)
		})
		if next < from || next > bound {
			return false, errors.New("markers: scan returned an invalid acknowledged prefix")
		}
		if c.ended == nil && c.attempt.Err() == nil {
			c.frontier = max(c.frontier, next)
		}
		if scanErr != nil {
			return false, scanErr
		}
		if next != bound {
			return false, errors.New("markers: scan stopped before its purge bound")
		}
	}
	if err := c.commit(ctx, c.frontier); err != nil {
		return false, err
	}
	if err := c.active(ctx); err != nil {
		return false, err
	}
	if c.clock.Now().Sub(started) >= passLimit {
		return false, context.DeadlineExceeded
	}
	if c.counted != nil {
		c.counted(c.bucket)
	}
	return true, nil
}

func (c *Collector) withAttempt(ctx context.Context) (context.Context, context.CancelFunc) {
	joined, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.attempt, cancel)
	if c.attempt.Err() != nil {
		cancel()
	}
	return joined, func() { stop(); cancel() }
}

func (c *Collector) active(ctx context.Context) error {
	if err := c.attempt.Err(); err != nil {
		return err
	}
	if c.ended != nil {
		return c.ended
	}
	return ctx.Err()
}

func (c *Collector) discard(err error) {
	c.records = [32]acknowledgment{}
	c.recordCount = 0
	c.frontier = 0
	c.initialized = false
	c.ended = err
}

func (c *Collector) inspect(ctx context.Context) (jsstore.BucketInfo, error) {
	if err := c.active(ctx); err != nil {
		return jsstore.BucketInfo{}, err
	}
	info, err := c.store.Info(ctx)
	if err != nil {
		return jsstore.BucketInfo{}, err
	}
	if info.StreamID == "" || info.Created.IsZero() {
		return jsstore.BucketInfo{}, errors.New("markers: bucket history has no identity or creation time")
	}
	if c.history.StreamID != "" && (info.StreamID != c.history.StreamID || !info.Created.Equal(c.history.Created) || info.LastSequence < c.history.LastSequence || info.FirstSequence < c.history.FirstSequence) {
		c.discard(ErrHistoryChanged)
		return jsstore.BucketInfo{}, ErrHistoryChanged
	}
	c.history = info
	return info, nil
}

func (c *Collector) checkpoint(ctx context.Context) (rolelease.KeyRead, *rolelease.MarkerCollectionCheckpoint, error) {
	if err := c.active(ctx); err != nil {
		return rolelease.KeyRead{}, nil, err
	}
	entry, err := c.store.GetFromLeader(ctx, c.key)
	if errors.Is(err, rolelease.ErrNotFound) {
		absent, err := c.store.Absent(ctx, c.key)
		if err != nil {
			return rolelease.KeyRead{}, nil, err
		}
		if !absent {
			return rolelease.KeyRead{}, nil, errors.New("markers: checkpoint absence was not confirmed")
		}
		return rolelease.KeyRead{}, nil, nil
	}
	if err != nil {
		return rolelease.KeyRead{}, nil, err
	}
	if entry.Key != c.key || entry.Revision == 0 || entry.Deleted {
		return rolelease.KeyRead{}, nil, errors.New("markers: checkpoint read is not a live revision of its key")
	}
	checkpoint, err := rolelease.DecodeMarkerCollectionCheckpoint(c.key, entry.Value)
	if err != nil {
		return rolelease.KeyRead{}, nil, err
	}
	return rolelease.KeyRead{Entry: entry, Found: true}, &checkpoint, nil
}

func (c *Collector) usable(checkpoint *rolelease.MarkerCollectionCheckpoint, info jsstore.BucketInfo) bool {
	return checkpoint != nil && checkpoint.Generation == c.generation && checkpoint.StreamID == info.StreamID && checkpoint.StreamCreated.Equal(info.Created) && checkpoint.Frontier <= info.LastSequence
}

func (c *Collector) current(frontier uint64) rolelease.MarkerCollectionCheckpoint {
	return rolelease.MarkerCollectionCheckpoint{Bucket: c.bucket, Generation: c.generation, StreamID: c.history.StreamID, StreamCreated: c.history.Created, Frontier: frontier}
}

func (c *Collector) batch(read rolelease.KeyRead, next rolelease.MarkerCollectionCheckpoint, rewrite bool) (*rolelease.Batch, error) {
	batch, err := rolelease.AdvanceMarkerCheckpoint(c.key, read, next)
	if err != nil || batch != nil || !rewrite {
		return batch, err
	}
	value, err := rolelease.EncodeMarkerCollectionCheckpoint(c.key, next)
	if err != nil {
		return nil, err
	}
	identical := rolelease.NewBatch(c.bucket, []rolelease.WriteKind{rolelease.WriteMarkerCheckpoint}, rolelease.UpdateOp(c.key, value, read.Entry.Revision))
	return &identical, nil
}

func (c *Collector) write(ctx context.Context, batch *rolelease.Batch) (uint64, error) {
	if err := c.active(ctx); err != nil {
		return 0, err
	}
	applied, err := c.store.Apply(ctx, *batch)
	if err != nil {
		return 0, err
	}
	if err := c.active(ctx); err != nil {
		return 0, err
	}
	if len(applied.Revisions) != 1 || applied.Revisions[0] == 0 || applied.Revisions[0] > rolelease.MaxCounter || applied.Revisions[0] <= c.history.LastSequence {
		return 0, fmt.Errorf("%w: checkpoint acknowledgment has no new stream sequence", rolelease.ErrAnswerLost)
	}
	c.history.LastSequence = applied.Revisions[0]
	return applied.Revisions[0], nil
}

func (c *Collector) commit(ctx context.Context, frontier uint64) error {
	for {
		info, err := c.inspect(ctx)
		if err != nil {
			return err
		}
		read, prior, err := c.checkpoint(ctx)
		if err != nil {
			return err
		}
		next := c.current(frontier)
		if c.usable(prior, info) {
			next.Frontier = max(frontier, prior.Frontier)
		}
		batch, err := c.batch(read, next, false)
		if err != nil || batch == nil {
			return err
		}
		_, err = c.write(ctx, batch)
		if errors.Is(err, rolelease.ErrConditionFailed) {
			continue
		}
		return err
	}
}

func (c *Collector) remember(record acknowledgment) (uint64, bool) {
	bound, found := c.prune(record.at)
	if c.recordCount > 0 && record.at.Sub(c.records[c.recordCount-1].at) == 0 {
		if record.sequence >= c.records[c.recordCount-1].sequence {
			c.records[c.recordCount-1] = record
		}
		return bound, found
	}
	if c.recordCount == len(c.records) {
		start := 0
		if found {
			start = 1
		}
		drop := start + 1
		smallest := time.Duration(math.MaxInt64)
		for i := start + 1; i < c.recordCount; i++ {
			nextAt := record.at
			if i+1 < c.recordCount {
				nextAt = c.records[i+1].at
			}
			if span := nextAt.Sub(c.records[i-1].at); span < smallest {
				smallest = span
				drop = i
			}
		}
		copy(c.records[drop:], c.records[drop+1:c.recordCount])
		c.recordCount--
	}
	c.records[c.recordCount] = record
	c.recordCount++
	return bound, found
}

func (c *Collector) prune(now time.Time) (uint64, bool) {
	kept, candidate := 0, -1
	for i := range c.recordCount {
		age := now.Sub(c.records[i].at)
		if age < 0 || age > maximumAge {
			continue
		}
		if age >= minimumAge {
			candidate = kept
		}
		c.records[kept] = c.records[i]
		kept++
	}
	if candidate > 0 {
		copy(c.records[:], c.records[candidate:kept])
		kept -= candidate
		candidate = 0
	}
	clear(c.records[kept:])
	c.recordCount = kept
	if candidate >= 0 {
		return c.records[candidate].sequence, true
	}
	return 0, false
}

func (c *Collector) deletable(key string) bool {
	info, err := rolelease.ParseKey(key)
	if err != nil || info.Bucket != c.bucket {
		return false
	}
	switch info.Kind {
	case rolelease.KindLease, rolelease.KindAdmission, rolelease.KindIndex, rolelease.KindControlOperation:
		return info.Generation != 0
	case rolelease.KindSuccessionLink:
		return true
	default:
		return false
	}
}
