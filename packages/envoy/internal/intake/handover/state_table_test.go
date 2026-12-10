package handover_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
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
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// handoverRig is one row's two buckets, envoy_webhook_redelivery and envoy_intake_state, made
// from the declaration on a NATS account of its own.
type handoverRig struct {
	redelivery natsgo.KeyValue
	state      natsgo.KeyValue
	clock      *clocktest.Fake
	logs       *logtest.Buffer
}

func newHandoverRig(t *testing.T) *handoverRig {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	intaketest.MakeStores(t, conn)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	redelivery, err := js.KeyValue(bus.WebhookRedeliveryBucket)
	require.NoError(t, err)
	state, err := js.KeyValue(bus.IntakeStateBucket)
	require.NoError(t, err)
	return &handoverRig{redelivery: redelivery, state: state, clock: clocktest.New(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)), logs: &logtest.Buffer{}}
}

// start is a processor's hand-over as a processor that starts makes it.
func (r *handoverRig) start(t *testing.T) *handover.Handover {
	t.Helper()
	started, err := handover.New(handover.Config{Redelivery: r.redelivery, State: r.state, Clock: r.clock, Logger: slog.New(slog.NewJSONHandler(r.logs, nil)), Metrics: metrics.New()})
	require.NoError(t, err, "start the hand-over")
	return started
}

// writeMarker writes the stopped marker as a Dispatch replica under DISPATCH_CI_LOOPS=intake writes
// it: the processor reads the key, whatever its value.
func (r *handoverRig) writeMarker(t *testing.T) {
	t.Helper()
	_, err := r.redelivery.Put(handover.MarkerKey, []byte(`{"replica":"example-replica","at":"2026-12-07T12:00:00Z"}`))
	require.NoError(t, err, "write the stopped marker")
}

// expireMarker ends the marker as its age limit does, leaving no key.
func (r *handoverRig) expireMarker(t *testing.T) {
	t.Helper()
	require.NoError(t, r.redelivery.Purge(handover.MarkerKey), "end the stopped marker")
}

// record is the taken-over record's revision, or 0 where there is none.
func (r *handoverRig) record(t *testing.T) uint64 {
	t.Helper()
	entry, err := r.state.Get(handover.RecordKey)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return 0
	}
	require.NoError(t, err, "read the taken-over record")
	return entry.Revision()
}

// decide is the state a hand-over reads, which must not fail.
func decide(t *testing.T, h *handover.Handover) handover.State {
	t.Helper()
	state, err := h.Decide(t.Context())
	require.NoError(t, err, "the hand-over's read")
	return state
}

// awaitStarts requires that h's loops may start: Await returns at once with no error.
func awaitStarts(t *testing.T, h *handover.Handover) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(t, h.Await(ctx), "the loops wait though the hand-over lets them start")
}

// The hand-over on the processor's side (R11 of dispatch://INFRA-8421): with no marker and no
// record the loops wait; the first read of the marker writes the taken-over record and starts
// them; and from then on a processor that starts starts them from the record, whether the marker
// has expired or is no longer rewritten. Each row runs on the stores of the declaration on a NATS
// account of its own. The rows that read a change of a bucket while the record is present are the
// reader's (handOverReaderRows, reader_test.go); its rows of envoy_ci_evidence wait for
// dispatch://INFRA-8376's evidence bucket and helper.
func TestTheHandOverStateTable(t *testing.T) {
	t.Parallel()

	t.Run("no marker, no record: loops wait", func(t *testing.T) {
		t.Parallel()
		rig := newHandoverRig(t)
		started := rig.start(t)
		require.Equal(t, handover.Waiting, decide(t, started))
		require.Zero(t, rig.record(t), "the hand-over wrote the taken-over record with no marker")
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		require.ErrorIs(t, started.Await(ctx), context.DeadlineExceeded, "the loops started with no marker and no record")
	})

	t.Run("marker written: loops start and the record is written", func(t *testing.T) {
		t.Parallel()
		rig := newHandoverRig(t)
		started := rig.start(t)
		require.Equal(t, handover.Waiting, decide(t, started))
		rig.writeMarker(t)
		require.Equal(t, handover.TookOver, decide(t, started))
		require.NotZero(t, rig.record(t), "the first read of the marker wrote no taken-over record")
		awaitStarts(t, started)
	})

	t.Run("marker expired, processor restarts: loops start from the record", func(t *testing.T) {
		t.Parallel()
		rig := newHandoverRig(t)
		rig.writeMarker(t)
		require.Equal(t, handover.TookOver, decide(t, rig.start(t)))
		taken := rig.record(t)
		require.NotZero(t, taken)
		rig.expireMarker(t)
		restarted := rig.start(t)
		require.Equal(t, handover.FromRecord, decide(t, restarted), "a processor that starts after the marker's expiry waits for it again")
		awaitStarts(t, restarted)
		require.Equal(t, taken, rig.record(t), "the restart wrote the taken-over record again")
	})

	t.Run("setting removed, processor restarts: loops start from the record", func(t *testing.T) {
		t.Parallel()
		rig := newHandoverRig(t)
		rig.writeMarker(t)
		require.Equal(t, handover.TookOver, decide(t, rig.start(t)))
		taken := rig.record(t)
		// The setting removed, no replica rewrites the marker: it stands until its age limit
		// ends it. A processor that starts meanwhile, and one that starts after, start the loops
		// from the record, which neither writes again.
		restarted := rig.start(t)
		require.Equal(t, handover.FromRecord, decide(t, restarted), "a processor that starts beside a marker no replica rewrites took over again")
		awaitStarts(t, restarted)
		rig.expireMarker(t)
		again := rig.start(t)
		require.Equal(t, handover.FromRecord, decide(t, again), "a processor that starts once no replica writes the marker waits for it again")
		awaitStarts(t, again)
		require.Equal(t, taken, rig.record(t), "a restart wrote the taken-over record again")
	})
	handOverReaderRows(t)
}
