package handover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The key-value operation header and the prefix of each bucket's cursor key.
const (
	operationKey = "KV-Operation"
	cursorPrefix = "handover.cursor."
)

// The reader's metrics (the spec's "Names a reader needs").
const (
	// ConflictsMetric counts by bucket each run of changes that neither the processor nor a
	// Dispatch fallback marked while the taken-over record is present.
	ConflictsMetric = "envoy_intake_handover_conflicts_total"
	// BlindStartsMetric counts each start of the reader more than BlindAfter after its last read.
	BlindStartsMetric = "envoy_intake_handover_blind_starts_total"
)

// The reader's bounds (R11).
const (
	// RunGap is how close two foreign changes of one bucket are to be one run, which is counted
	// once.
	RunGap = time.Minute
	// BlindAfter is how long after the reader's last read a start counts as blind: the shortest
	// age a bucket it reads removes a change at, envoy_webhook_redelivery's 72 hours.
	BlindAfter = 72 * time.Hour
	// stallLogEvery bounds the ERROR line of a reader that cannot read to one a minute.
	stallLogEvery = time.Minute
	// readEvery is how often Run reads each bucket again from its cursor.
	readEvery = time.Second
	// fetchWait bounds the wait for each message of a catch-up whose last sequence the stream
	// already holds.
	fetchWait = 5 * time.Second
)

// Buckets is the buckets the reader reads, in the order it reads them: envoy_ci_state and
// envoy_webhook_redelivery. The evidence bucket envoy_ci_evidence joins them with dispatch://INFRA-8376.
var Buckets = []string{bus.CIStateBucket, bus.WebhookRedeliveryBucket}

// CursorKey is bucket's cursor key in envoy_intake_state.
func CursorKey(bucket string) string { return cursorPrefix + bucket }

// Cursor is a bucket's cursor: the last stream sequence the reader accounted, and when it read.
type Cursor struct {
	Sequence uint64    `json:"sequence"`
	At       time.Time `json:"at"`
	// LastForeign is the stream timestamp of the last foreign change accounted by Sequence.
	// It keeps one run together across reader restarts; older cursors have no open run.
	LastForeign time.Time `json:"last_foreign,omitzero"`
}

// ReaderConfig is one processor's hand-over reader.
type ReaderConfig struct {
	// Streams reads each bucket's stream (KV_<bucket>): its info, and its changes with nats.go's
	// ordered, headers-only push consumer, whose calls (the consumer's create and delete and its
	// flow control) the processor's grant holds on the buckets the reader reads
	// (natsgrant.IntakeProcessor), as the key-value watch's are.
	Streams nats.JetStreamContext
	// State is envoy_intake_state, which keeps each bucket's cursor (CursorKey).
	State nats.KeyValue
	// Buckets is the buckets read, Buckets where nil.
	Buckets []string
	// Clock stamps each cursor and judges a blind start.
	Clock   clock.Clock
	Logger  *slog.Logger
	Metrics *metrics.Registry
}

// Reader is the hand-over's reader: it reads every change of each bucket in order from the
// bucket's cursor, and counts each run of foreign changes - changes with neither the processor's
// mark nor a Dispatch fallback's, the stopped marker's rewrite excepted - once, in
// envoy_intake_handover_conflicts_total{bucket}, logging the run at ERROR when it opens. A run is
// the foreign changes of one bucket that come within RunGap of one another, by the stream's own
// time of each. It saves the cursor after each run it counts and at the end of each read, so a
// crash between a count and its save counts that run again, never none. No write of the processor
// waits on it: a read that fails is logged at ERROR once a minute, named by Stalled, and the next
// read catches up from the cursor.
type Reader struct {
	config    ReaderConfig
	conflicts *metrics.Counter
	blind     *metrics.Counter

	mu        sync.Mutex
	started   bool
	stall     error
	stallLine time.Time
}

// NewReader is the reader config describes, its two counters registered on config.Metrics.
func NewReader(config ReaderConfig) (*Reader, error) {
	if config.Streams == nil || config.State == nil {
		return nil, errors.New("intake handover reader: the streams and the state bucket are required")
	}
	if config.Buckets == nil {
		config.Buckets = Buckets
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	if config.Metrics == nil {
		config.Metrics = metrics.New()
	}
	return &Reader{
		config:    config,
		conflicts: config.Metrics.NewCounter(ConflictsMetric, "Runs of changes of a CI bucket that neither the intake processor nor a Dispatch fallback marked while the taken-over record is present, by bucket."),
		blind:     config.Metrics.NewCounter(BlindStartsMetric, "Starts of the hand-over's reader more than 72 hours after its last read, whose span may hold uncounted changes."),
	}, nil
}

// Metrics is the registry the reader counts on (ReaderConfig.Metrics).
func (r *Reader) Metrics() *metrics.Registry { return r.config.Metrics }

// FirstCursors writes each bucket's cursor at its stream's last sequence now, where it has none,
// so no change from before the hand-over counts (Config.Cursors).
func (r *Reader) FirstCursors(ctx context.Context) error {
	for _, bucket := range r.config.Buckets {
		if _, found, err := r.cursor(bucket); err != nil || found {
			if err != nil {
				return err
			}
			continue
		}
		last, _, err := r.bounds(ctx, bucket)
		if err != nil {
			return err
		}
		if err := r.firstCursor(bucket, last); err != nil {
			return err
		}
	}
	return nil
}

// Run reads every bucket from its cursor every readEvery until ctx ends.
func (r *Reader) Run(ctx context.Context) {
	for {
		_ = r.ReadOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-r.config.Clock.After(readEvery):
		}
	}
}

// Stalled is why the reader could not read at its last read, nil when it read: the processor's
// readiness names it.
func (r *Reader) Stalled() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stall
}

// ReadOnce reads each bucket from its cursor to its stream's last sequence of the moment it
// starts, counting each run of foreign changes, and saves each cursor. The first read of a reader
// judges a blind start. Its error is the first read that failed, which Stalled names too.
func (r *Reader) ReadOnce(ctx context.Context) error {
	r.mu.Lock()
	first := !r.started
	r.started = true
	r.mu.Unlock()
	if first {
		r.judgeBlindStart()
	}
	var failed error
	for _, bucket := range r.config.Buckets {
		if err := r.readBucket(ctx, bucket); err != nil && failed == nil {
			failed = fmt.Errorf("read %s: %w", bucket, err)
		}
	}
	r.stalled(failed)
	return failed
}

// judgeBlindStart logs at ERROR and counts one blind start where a bucket's cursor was saved more
// than BlindAfter before now.
func (r *Reader) judgeBlindStart() {
	now := r.config.Clock.Now()
	for _, bucket := range r.config.Buckets {
		cursor, found, err := r.cursor(bucket)
		if err != nil || !found || now.Sub(cursor.At) <= BlindAfter {
			continue
		}
		r.blind.Inc()
		r.config.Logger.Error("intake handover reader: a start more than 72 hours after the reader's last read; changes of that span may be uncounted, since each bucket removes a change past its age",
			"bucket", bucket, "last_read", cursor.At.UTC().Format(time.RFC3339), "stopped_for", now.Sub(cursor.At).Round(time.Second).String())
		return
	}
}

// stalled records the outcome of a read: a failure is named by Stalled and logged at ERROR at most
// once each stallLogEvery; a read that worked clears it.
func (r *Reader) stalled(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stall = err
	if err == nil {
		return
	}
	if now := r.config.Clock.Now(); r.stallLine.IsZero() || now.Sub(r.stallLine) >= stallLogEvery {
		r.stallLine = now
		r.config.Logger.Error("intake handover reader: cannot read; no write waits on it, and it catches up from its cursors once it can", "error", err)
	}
}

// readBucket reads bucket from its cursor to the last sequence its stream holds now. A bucket with
// no cursor starts at that sequence; a cursor before the stream's first sequence goes on from it,
// since the bucket removed the changes between for their age.
func (r *Reader) readBucket(ctx context.Context, bucket string) error {
	last, firstSeq, err := r.bounds(ctx, bucket)
	if err != nil {
		return err
	}
	cursor, found, err := r.cursor(bucket)
	if err != nil {
		return err
	}
	if !found {
		return r.firstCursor(bucket, last)
	}
	start := cursor.Sequence + 1
	if start < firstSeq {
		start = firstSeq
	}
	if start > last {
		return r.save(bucket, cursor)
	}
	consumer, err := r.config.Streams.SubscribeSync("$KV."+bucket+".>", nats.BindStream("KV_"+bucket), nats.OrderedConsumer(),
		nats.HeadersOnly(), nats.StartSequence(start), nats.Context(ctx))
	if err != nil {
		return err
	}
	defer func() { _ = consumer.Unsubscribe() }()
	for cursor.Sequence < last {
		msg, err := consumer.NextMsg(fetchWait)
		if err != nil {
			_ = r.save(bucket, cursor)
			return err
		}
		meta, err := msg.Metadata()
		if err != nil {
			_ = r.save(bucket, cursor)
			return err
		}
		cursor.Sequence = meta.Sequence.Stream
		if r.change(bucket, msg, meta, &cursor) {
			if err := r.save(bucket, cursor); err != nil {
				return err
			}
		}
	}
	return r.save(bucket, cursor)
}

// change accounts one change of bucket and reports whether it opened a run, which it counted.
func (r *Reader) change(bucket string, msg *nats.Msg, meta *nats.MsgMetadata, cursor *Cursor) bool {
	key := strings.TrimPrefix(msg.Subject, "$KV."+bucket+".")
	switch writer := msg.Header.Get(bus.WriterHeader); {
	case writer == bus.IntakeProcessorMark.String(), writer == bus.DispatchFallbackMark.String():
		return false
	case bucket == bus.WebhookRedeliveryBucket && key == MarkerKey:
		// The stopped replica's rewrite of the marker, every 10 minutes: no loop's write.
		return false
	}
	operation := msg.Header.Get(operationKey)
	if operation == "" {
		operation = "PUT"
	}
	previous := cursor.LastForeign
	cursor.LastForeign = meta.Timestamp
	fields := []any{"bucket", bucket, "key", key, "operation", operation, "sequence", meta.Sequence.Stream, "writer", msg.Header.Get(bus.WriterHeader)}
	if !previous.IsZero() && meta.Timestamp.Sub(previous) <= RunGap {
		r.config.Logger.Warn("intake handover reader: a further change of the run of unmarked changes counted above", fields...)
		return false
	}
	r.conflicts.Inc([2]string{"bucket", bucket})
	r.config.Logger.Error("intake handover reader: a change no intake processor or Dispatch fallback marked while the taken-over record is present: a Dispatch replica runs a CI loop; stop the replica that runs loops (DISPATCH_CI_LOOPS unset or dispatch)", fields...)
	return true
}

// bounds is the last and the first sequence bucket's stream holds now.
func (r *Reader) bounds(ctx context.Context, bucket string) (last, first uint64, err error) {
	info, err := r.config.Streams.StreamInfo("KV_"+bucket, nats.Context(ctx))
	if err != nil {
		return 0, 0, err
	}
	return info.State.LastSeq, info.State.FirstSeq, nil
}

// cursor reads bucket's cursor, and whether there is one.
func (r *Reader) cursor(bucket string) (Cursor, bool, error) {
	entry, err := r.config.State.Get(CursorKey(bucket))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return Cursor{}, false, nil
	}
	if err != nil {
		return Cursor{}, false, fmt.Errorf("read %s: %w", CursorKey(bucket), err)
	}
	var cursor Cursor
	if err := json.Unmarshal(entry.Value(), &cursor); err != nil {
		return Cursor{}, false, fmt.Errorf("decode %s: %w", CursorKey(bucket), err)
	}
	return cursor, true, nil
}

// firstCursor creates bucket's first cursor without replacing an existing cursor. A conflict
// counts as initialized only once a valid cursor can be read: a competing proposal still in flight
// leaves the original conflict for the hand-over's existing retry.
func (r *Reader) firstCursor(bucket string, sequence uint64) error {
	value, err := json.Marshal(Cursor{Sequence: sequence, At: r.config.Clock.Now().UTC()})
	if err != nil {
		return err
	}
	_, err = r.config.State.Create(CursorKey(bucket), value)
	if bus.IsCASConflict(err) {
		_, found, readErr := r.cursor(bucket)
		if readErr == nil && found {
			return nil
		}
		if readErr != nil {
			err = errors.Join(err, readErr)
		}
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", CursorKey(bucket), err)
	}
	return nil
}

// save writes bucket's accounted sequence and run state, stamped with the time of this read.
func (r *Reader) save(bucket string, cursor Cursor) error {
	cursor.At = r.config.Clock.Now().UTC()
	value, err := json.Marshal(cursor)
	if err != nil {
		return err
	}
	if _, err := r.config.State.Put(CursorKey(bucket), value); err != nil {
		return fmt.Errorf("write %s: %w", CursorKey(bucket), err)
	}
	return nil
}
