package handover_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readerRig is one row's stores for the hand-over's reader: the declared stores and
// envoy_ci_state on a NATS account of their own, the processor's and a Dispatch fallback's marked
// handles of each bucket the reader reads, a replica outside intake mode's unmarked handle of each,
// and the processor's envoy_intake_state.
type readerRig struct {
	state               natsgo.KeyValue
	processor, fallback map[string]bus.KeyValue
	unmarked            map[string]bus.KeyValue
	clock               *clocktest.Fake
	logs                *logtest.Buffer
	registry            *metrics.Registry
	conn                *natsgo.Conn
	js                  natsgo.JetStreamContext
}

func newReaderRig(t *testing.T) *readerRig {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	intaketest.MakeStores(t, conn)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, History: 1, TTL: 7 * 24 * time.Hour, Storage: natsgo.FileStorage})
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	state, err := js.KeyValue(bus.IntakeStateBucket)
	require.NoError(t, err)
	rig := &readerRig{state: state, processor: map[string]bus.KeyValue{}, fallback: map[string]bus.KeyValue{}, unmarked: map[string]bus.KeyValue{},
		clock: clocktest.New(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)), logs: &logtest.Buffer{}, registry: metrics.New(), conn: conn, js: js}
	for _, bucket := range handover.Buckets {
		plain, err := bus.OpenKeyValue(t.Context(), conn, js, bucket)
		require.NoError(t, err, "open %s", bucket)
		rig.unmarked[bucket] = plain
		rig.processor[bucket] = plain.MarkedBy(bus.IntakeProcessorMark)
		rig.fallback[bucket] = plain.MarkedBy(bus.DispatchFallbackMark)
	}
	return rig
}

// reader is a processor's reader as a processor that starts makes it, counting on the rig's one
// registry, so the counts of a restarted reader add to the ones before.
func (r *readerRig) reader(t *testing.T) *handover.Reader {
	t.Helper()
	reader, err := handover.NewReader(handover.ReaderConfig{Streams: r.js, State: r.state, Clock: r.clock,
		Logger: slog.New(slog.NewJSONHandler(r.logs, nil)), Metrics: metrics.New()})
	require.NoError(t, err)
	return reader
}

// handedOver writes the first cursors as the hand-over writes them with its record.
func (r *readerRig) handedOver(t *testing.T, reader *handover.Reader) {
	t.Helper()
	require.NoError(t, reader.FirstCursors(t.Context()), "the first cursors at the hand-over")
}

// read is one read of every bucket, which must not fail.
func read(t *testing.T, reader *handover.Reader) {
	t.Helper()
	require.NoError(t, reader.ReadOnce(t.Context()), "the reader's read")
}

// conflicts is each bucket's count of runs a reader counted, read from its registry's exposition.
func conflicts(t *testing.T, readers ...*handover.Reader) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, reader := range readers {
		for line := range strings.Lines(string(reader.Metrics().Text("envoy_intake_handover_conflicts_total"))) {
			var bucket string
			var n int
			if _, err := fmt.Sscanf(strings.TrimSpace(line), `envoy_intake_handover_conflicts_total{bucket=%q} %d`, &bucket, &n); err == nil {
				counts[bucket] += n
			}
		}
	}
	return counts
}

// blindStarts is the count of blind starts a reader counted.
func blindStarts(t *testing.T, reader *handover.Reader) int {
	t.Helper()
	var n int
	for line := range strings.Lines(string(reader.Metrics().Text("envoy_intake_handover_blind_starts_total"))) {
		if _, err := fmt.Sscanf(strings.TrimSpace(line), "envoy_intake_handover_blind_starts_total %d", &n); err == nil {
			return n
		}
	}
	return 0
}

func put(t *testing.T, kv bus.KeyValue, key, value string) uint64 {
	t.Helper()
	revision, err := kv.Put(key, []byte(value))
	require.NoError(t, err, "put %s", key)
	return revision
}

// cursors is each bucket's cursor the reader keeps in envoy_intake_state, decoded.
func (r *readerRig) cursors(t *testing.T) map[string]handover.Cursor {
	t.Helper()
	cursors := map[string]handover.Cursor{}
	for _, bucket := range handover.Buckets {
		entry, err := r.state.Get(handover.CursorKey(bucket))
		require.NoError(t, err, "the cursor of %s", bucket)
		var cursor handover.Cursor
		require.NoError(t, json.Unmarshal(entry.Value(), &cursor), "the cursor of %s does not decode", bucket)
		cursors[bucket] = cursor
	}
	return cursors
}

// opened is the key each run of foreign changes opened at, by bucket, in the order written logs
// them: the key of each ERROR line a reader wrote as it counted a run.
func opened(t *testing.T, written string) map[string][]string {
	t.Helper()
	runs := map[string][]string{}
	for _, line := range logtest.JSONLines(t, written) {
		if line["level"] != "ERROR" || !strings.Contains(fmt.Sprint(line["msg"]), "a change no intake processor or Dispatch fallback marked") {
			continue
		}
		bucket := fmt.Sprint(line["bucket"])
		runs[bucket] = append(runs[bucket], fmt.Sprint(line["key"]))
	}
	return runs
}

const (
	ciState    = bus.CIStateBucket
	redelivery = bus.WebhookRedeliveryBucket
)

// The rows of TestTheHandOverStateTable that read a change of a bucket while the record is
// present (R11): the reader counts by the bucket changed, each run of changes no intake processor
// or Dispatch fallback marked once, and nothing of the processor's own writes or the stopped
// replica's rewrite of the marker.
func handOverReaderRows(t *testing.T) {
	t.Run("a Dispatch replica runs a loop while the record is present: the reconcile pass's record write, one run under envoy_ci_state", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		put(t, rig.unmarked[ciState], "acme.widgets.7.abcdef", `{"checks":{}}`)
		read(t, reader)
		require.Equal(t, map[string]int{ciState: 1}, conflicts(t, reader))
		require.Contains(t, rig.logs.String(), `"level":"ERROR"`, "the run was not logged at ERROR")
	})
	t.Run("a Dispatch replica runs a loop while the record is present: the verify loop's request delete, one run under envoy_ci_state", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		revision := put(t, rig.processor[ciState], "verify.acme.widgets.7.abcdef", "{}")
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		require.NoError(t, rig.unmarked[ciState].DeleteExact("verify.acme.widgets.7.abcdef", revision))
		read(t, reader)
		require.Equal(t, map[string]int{ciState: 1}, conflicts(t, reader))
	})
	t.Run("a Dispatch replica runs a loop while the record is present: the redelivery sweep's record, one run under envoy_webhook_redelivery", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		put(t, rig.unmarked[redelivery], "guid.0123", "{}")
		put(t, rig.unmarked[redelivery], "cursor", "{}")
		read(t, reader)
		require.Equal(t, map[string]int{redelivery: 1}, conflicts(t, reader))
	})
	t.Run("a Dispatch change while the processor is stopped: counted once it starts", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		rig.handedOver(t, rig.reader(t))
		put(t, rig.unmarked[ciState], "acme.widgets.8.abcdef", "{}")
		restarted := rig.reader(t)
		read(t, restarted)
		require.Equal(t, map[string]int{ciState: 1}, conflicts(t, restarted))
	})
	t.Run("the processor's own writes, and its own writes just before a crash: no conflict once it starts", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		revision := put(t, rig.processor[ciState], "read.acme.widgets.9.abcdef", "{}")
		require.NoError(t, rig.processor[ciState].DeleteExact("read.acme.widgets.9.abcdef", revision))
		put(t, rig.processor[redelivery], "guid.4567", "{}")
		put(t, rig.processor[redelivery], "pending.20261207.12.00.4567", "")
		require.NoError(t, rig.processor[redelivery].Delete("pending.20261207.12.00.4567"))
		read(t, reader)
		require.Empty(t, conflicts(t, reader))
	})
	t.Run("the marker rewritten by the stopped replica: no conflict", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		put(t, rig.unmarked[redelivery], handover.MarkerKey, `{"replica":"example-replica","at":"2026-12-07T12:00:00Z"}`)
		put(t, rig.unmarked[redelivery], handover.MarkerKey, `{"replica":"example-replica","at":"2026-12-07T12:10:00Z"}`)
		read(t, reader)
		require.Empty(t, conflicts(t, reader))
	})
	t.Run("two foreign changes of one bucket within 1 minute: one run", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		put(t, rig.unmarked[ciState], "acme.widgets.10.abcdef", "{}")
		put(t, rig.unmarked[ciState], "acme.widgets.11.abcdef", "{}")
		read(t, reader)
		require.Equal(t, map[string]int{ciState: 1}, conflicts(t, reader))
	})
	t.Run("a Dispatch write that another Dispatch write replaces before it is read: the later one counted, one run", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		put(t, rig.unmarked[ciState], "acme.widgets.12.abcdef", "first")
		put(t, rig.unmarked[ciState], "acme.widgets.12.abcdef", "second")
		read(t, reader)
		require.Equal(t, map[string]int{ciState: 1}, conflicts(t, reader))
	})
	t.Run("a Dispatch write that the processor's own write replaces before it is read: not counted, as R11 promises no replay", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		put(t, rig.unmarked[ciState], "acme.widgets.13.abcdef", "dispatch")
		put(t, rig.processor[ciState], "acme.widgets.13.abcdef", "processor")
		read(t, reader)
		require.Empty(t, conflicts(t, reader))
	})
	t.Run("a stale conditional delete leaves the newer request: its conflict returned unchanged, and no count", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		stale := put(t, rig.processor[ciState], "verify.acme.widgets.14.abcdef", "first")
		newer := put(t, rig.processor[ciState], "verify.acme.widgets.14.abcdef", "second")
		err := rig.processor[ciState].DeleteExact("verify.acme.widgets.14.abcdef", stale)
		require.True(t, bus.IsCASConflict(err), "the stale delete's error %v is no conflict", err)
		entry, err := rig.unmarked[ciState].Get("verify.acme.widgets.14.abcdef")
		require.NoError(t, err)
		require.Equal(t, newer, entry.Revision(), "the stale delete removed the newer request")
		read(t, reader)
		require.Empty(t, conflicts(t, reader))
	})
	t.Run("the first cursor at the hand-over: no record from before it counts", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		put(t, rig.unmarked[ciState], "acme.widgets.15.abcdef", "{}")
		put(t, rig.unmarked[redelivery], "guid.89ab", "{}")
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		for _, bucket := range handover.Buckets {
			entry, err := rig.state.Get(handover.CursorKey(bucket))
			require.NoError(t, err, "the first cursor of %s", bucket)
			var cursor handover.Cursor
			require.NoError(t, json.Unmarshal(entry.Value(), &cursor))
			require.NotZero(t, cursor.Sequence, "the first cursor of %s names no sequence", bucket)
		}
		read(t, reader)
		require.Empty(t, conflicts(t, reader))
	})
	t.Run("a start after 72 hours stopped: logged at ERROR and counted as a blind start", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		rig.handedOver(t, rig.reader(t))
		rig.clock.Advance(handover.BlindAfter + time.Hour)
		restarted := rig.reader(t)
		read(t, restarted)
		require.Equal(t, 1, blindStarts(t, restarted))
		require.Contains(t, rig.logs.String(), "more than 72 hours after the reader's last read")
		again := rig.reader(t)
		read(t, again)
		require.Zero(t, blindStarts(t, again), "a start right after a read counted as blind")
	})
	t.Run("a crash between a run's count and its cursor's save: the run counted again", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		before, err := rig.state.Get(handover.CursorKey(ciState))
		require.NoError(t, err)
		put(t, rig.unmarked[ciState], "acme.widgets.16.abcdef", "{}")
		read(t, reader)
		// The crash: the count landed, the cursor's save did not.
		_, err = rig.state.Put(handover.CursorKey(ciState), before.Value())
		require.NoError(t, err)
		restarted := rig.reader(t)
		read(t, restarted)
		require.Equal(t, map[string]int{ciState: 2}, conflicts(t, reader, restarted))
	})
	t.Run("the reader's consumer refused: no write waits, the stall logged at ERROR and named by readiness, then the reader catches up from its cursor", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		const absent = "envoy_handover_absent"
		reader, err := handover.NewReader(handover.ReaderConfig{Streams: rig.js, State: rig.state, Buckets: []string{ciState, absent}, Clock: rig.clock,
			Logger: slog.New(slog.NewJSONHandler(rig.logs, nil)), Metrics: metrics.New()})
		require.NoError(t, err)
		_, err = rig.state.Put(handover.CursorKey(absent), []byte(`{"sequence":0,"at":"2026-12-07T12:00:00Z"}`))
		require.NoError(t, err)
		require.NoError(t, reader.FirstCursors(t.Context()))
		put(t, rig.unmarked[ciState], "acme.widgets.17.abcdef", "{}")
		require.Error(t, reader.ReadOnce(t.Context()), "a read of a stream that refuses its consumer")
		require.Error(t, reader.Stalled(), "readiness names no stall")
		require.Contains(t, rig.logs.String(), "intake handover reader: cannot read")
		require.Equal(t, map[string]int{ciState: 1}, conflicts(t, reader), "the bucket the reader could read was not read")
		testnats.CreateKeyValueOn(t, rig.conn, &natsgo.KeyValueConfig{Bucket: absent, History: 1, Storage: natsgo.FileStorage})
		read(t, reader)
		require.NoError(t, reader.Stalled(), "readiness still names the stall once the reader reads")
	})
	t.Run("a change the bucket removes for its age (1 second here) before the reader reads it: not counted, and the reader goes on from the bucket's first sequence", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		const aged = "envoy_handover_aged"
		bucket := testnats.CreateKeyValueOn(t, rig.conn, &natsgo.KeyValueConfig{Bucket: aged, History: 1, TTL: time.Second, Storage: natsgo.FileStorage})
		reader, err := handover.NewReader(handover.ReaderConfig{Streams: rig.js, State: rig.state, Buckets: []string{aged}, Clock: rig.clock,
			Logger: slog.New(slog.NewJSONHandler(rig.logs, nil)), Metrics: metrics.New()})
		require.NoError(t, err)
		require.NoError(t, reader.FirstCursors(t.Context()))
		removed, err := bucket.Put("removed.for.its.age", []byte("{}"))
		require.NoError(t, err)
		testwait.Until(t, "the bucket to remove the change for its age", func() (string, bool) {
			info, err := rig.js.StreamInfo("KV_" + aged)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("first sequence %d, last %d, messages %d", info.State.FirstSeq, info.State.LastSeq, info.State.Msgs), info.State.FirstSeq > removed
		})
		read(t, reader)
		require.Empty(t, conflicts(t, reader), "a change the bucket removed for its age was counted")
		later, err := bucket.Put("after.the.removal", []byte("{}"))
		require.NoError(t, err)
		read(t, reader)
		require.Equal(t, map[string]int{aged: 1}, conflicts(t, reader), "the change after the removal, from the bucket's first sequence on, was not counted")
		require.Equal(t, map[string][]string{aged: {"after.the.removal"}}, opened(t, rig.logs.String()), "a run opened at a change the reader did not read from the bucket's first sequence")
		entry, err := rig.state.Get(handover.CursorKey(aged))
		require.NoError(t, err)
		var cursor handover.Cursor
		require.NoError(t, json.Unmarshal(entry.Value(), &cursor))
		require.Equal(t, later, cursor.Sequence, "the cursor is not at the change read after the removal")
	})
}

// The reader counts as a conflict only a change that carries neither the processor's mark nor a
// Dispatch fallback's (R11), for each bucket it reads: a fallback write, one delayed past the start
// of coverage, so that it lands after the processor's own write of the key, and an unmarked change
// of a replica outside intake mode, of which only the last is counted. The evidence row
// (envoy_ci_evidence) waits for dispatch://INFRA-8376's helper.
func TestOnlyAnUnmarkedChangeIsAConflict(t *testing.T) {
	t.Parallel()
	for _, bucket := range handover.Buckets {
		t.Run(bucket, func(t *testing.T) {
			t.Parallel()
			rig := newReaderRig(t)
			reader := rig.reader(t)
			rig.handedOver(t, reader)
			put(t, rig.fallback[bucket], "fallback.key", "fallback")
			revision := put(t, rig.fallback[bucket], "fallback.request", "request")
			require.NoError(t, rig.fallback[bucket].DeleteExact("fallback.request", revision), "a fallback request delete")
			read(t, reader)
			require.Empty(t, conflicts(t, reader), "a Dispatch fallback's marked writes counted")
			put(t, rig.processor[bucket], "covered.key", "processor")
			put(t, rig.fallback[bucket], "covered.key", "fallback delayed past the start of coverage")
			read(t, reader)
			require.Empty(t, conflicts(t, reader), "a fallback write delayed past the start of coverage counted")
			put(t, rig.unmarked[bucket], "outside.key", "a replica outside intake mode")
			read(t, reader)
			require.Equal(t, map[string]int{bucket: 1}, conflicts(t, reader), "the unmarked change of a replica outside intake mode")
		})
	}
}

// Each bucket the reader reads keeps a cursor of its own in envoy_intake_state,
// handover.cursor.<bucket> (R11): a change of one bucket alone moves that bucket's cursor to the
// change's stream sequence, stamped with the time of the read, and leaves every other bucket's
// sequence where it stood; and a reader that starts again resumes each bucket from its own cursor,
// though the buckets' streams stand at different sequences, so it counts each bucket's change made
// while it was stopped and reads no change it had accounted before. The cursor of
// envoy_ci_evidence joins with dispatch://INFRA-8376's bucket (handover.Buckets).
func TestEachBucketKeepsItsOwnCursor(t *testing.T) {
	t.Parallel()
	for _, changed := range handover.Buckets {
		t.Run("a change of "+changed+" moves its own cursor alone", func(t *testing.T) {
			t.Parallel()
			rig := newReaderRig(t)
			reader := rig.reader(t)
			rig.handedOver(t, reader)
			before := rig.cursors(t)
			rig.clock.Advance(time.Minute)
			sequence := put(t, rig.unmarked[changed], "own.cursor", "{}")
			read(t, reader)
			after := rig.cursors(t)
			for _, bucket := range handover.Buckets {
				if bucket != changed {
					require.Equal(t, before[bucket].Sequence, after[bucket].Sequence, "a change of %s moved the cursor of %s", changed, bucket)
					continue
				}
				require.Equal(t, sequence, after[bucket].Sequence, "the cursor of %s names no sequence of its change", bucket)
				require.True(t, after[bucket].At.Equal(rig.clock.Now()), "the cursor of %s holds the time %s, not the time of the read, %s", bucket, after[bucket].At, rig.clock.Now())
			}
			require.Equal(t, map[string]int{changed: 1}, conflicts(t, reader))
		})
	}
	t.Run("a restart resumes each bucket from its own cursor", func(t *testing.T) {
		t.Parallel()
		rig := newReaderRig(t)
		reader := rig.reader(t)
		rig.handedOver(t, reader)
		// A run the first reader accounts sets envoy_ci_state's cursor past
		// envoy_webhook_redelivery's, so a bucket resumed from the other's cursor either reads
		// that run again or misses its own change.
		for i := range 5 {
			put(t, rig.unmarked[ciState], fmt.Sprintf("acme.widgets.%d.accounted", i), "{}")
		}
		read(t, reader)
		require.Equal(t, map[string]int{ciState: 1}, conflicts(t, reader))
		accounted := rig.cursors(t)
		require.Greater(t, accounted[ciState].Sequence, accounted[redelivery].Sequence, "the two buckets' cursors stand at one sequence")
		const whileStopped = "changed.while.stopped"
		last := map[string]uint64{}
		for _, bucket := range handover.Buckets {
			last[bucket] = put(t, rig.unmarked[bucket], whileStopped, "{}")
		}
		from := rig.logs.Len()
		restarted := rig.reader(t)
		read(t, restarted)
		require.Equal(t, map[string]int{ciState: 1, redelivery: 1}, conflicts(t, restarted), "the restarted reader did not count each bucket's change made while it was stopped")
		require.Equal(t, map[string][]string{ciState: {whileStopped}, redelivery: {whileStopped}}, opened(t, rig.logs.String()[from:]),
			"the restarted reader opened a run at a change it had accounted before")
		for bucket, cursor := range rig.cursors(t) {
			require.Equal(t, last[bucket], cursor.Sequence, "the cursor of %s after the restart's read", bucket)
		}
	})
}
