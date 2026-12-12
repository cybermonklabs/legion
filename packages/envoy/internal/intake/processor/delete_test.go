//go:build unix

package processor_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// objectCalls records, on a connection of the test's own, each purge request of a body store's
// stream and each meta record written to it, so a delete that writes a marker shows.
type objectCalls struct {
	mu      sync.Mutex
	purges  []natsgo.StreamPurgeRequest
	markers []string
}

// recordObjectCalls records the purges of bucket's stream and the delete markers written to its
// meta subjects, from now until the test ends.
func recordObjectCalls(t testing.TB, rig *proctest.Rig, bucket string) *objectCalls {
	t.Helper()
	conn := testnats.Connect(t, rig.URL)
	t.Cleanup(conn.Close)
	calls := &objectCalls{}
	_, err := conn.Subscribe("$JS.API.STREAM.PURGE.OBJ_"+bucket, func(msg *natsgo.Msg) {
		var request natsgo.StreamPurgeRequest
		_ = json.Unmarshal(msg.Data, &request)
		calls.mu.Lock()
		calls.purges = append(calls.purges, request)
		calls.mu.Unlock()
	})
	require.NoError(t, err)
	_, err = conn.Subscribe("$O."+bucket+".M.>", func(msg *natsgo.Msg) {
		var info natsgo.ObjectInfo
		if json.Unmarshal(msg.Data, &info) == nil && !info.Deleted {
			return
		}
		calls.mu.Lock()
		calls.markers = append(calls.markers, msg.Subject)
		calls.mu.Unlock()
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	return calls
}

// metaSubject is the meta subject of the object name of bucket, as nats.go names it.
func metaSubject(bucket, name string) string {
	return "$O." + bucket + ".M." + base64.URLEncoding.EncodeToString([]byte(name))
}

// awaitTwoPurges waits until the calls hold a purge of the chunks of a delete of the object name
// of bucket and then a purge of its meta subject below a sequence, and requires that no delete
// marker was written.
func (c *objectCalls) awaitTwoPurges(t testing.TB, bucket, name string) {
	t.Helper()
	meta := metaSubject(bucket, name)
	testwait.Until(t, "the delete's two purges of "+name, func() (string, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		require.Empty(t, c.markers, "a delete wrote a delete marker, as nats.go's Delete does")
		for i, purge := range c.purges {
			if strings.HasPrefix(purge.Subject, "$O."+bucket+".C.") {
				for _, after := range c.purges[i+1:] {
					if after.Subject == meta && after.Sequence > 0 {
						return "", true
					}
				}
			}
		}
		encoded, _ := json.Marshal(c.purges)
		return string(encoded), false
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	require.Empty(t, c.markers, "a delete wrote a delete marker, as nats.go's Delete does")
}

// purgeHook is a JetStream context whose purges each run before first, which may fail one.
type purgeHook struct {
	natsgo.JetStreamContext
	before func(request *natsgo.StreamPurgeRequest) error
}

func (j purgeHook) PurgeStream(stream string, opts ...natsgo.JSOpt) error {
	for _, opt := range opts {
		if request, ok := opt.(*natsgo.StreamPurgeRequest); ok {
			if err := j.before(request); err != nil {
				return err
			}
		}
	}
	return j.JetStreamContext.PurgeStream(stream, opts...)
}

// largeBody is a body above delivery.InlineLimit, of fill.
func largeBody(fill byte) []byte { return bytes.Repeat([]byte{fill}, delivery.InlineLimit+200<<10) }

// objectName is a name of the body store's form for a body of fill under attempt.
func objectName(attempt string) string {
	identity, err := delivery.NewIdentity(delivery.GitHub, "a1d2c3e4-0000-4000-8000-000000001299", strings.Repeat("d", 64))
	if err != nil {
		panic(err)
	}
	return delivery.ObjectName(identity, attempt)
}

// Each delete of an object, by either program, in either body store, is two purges and writes
// nothing (R7): first the object's chunks, then its meta subject below the sequence after the meta
// record it read, never nats.go's Delete, which writes a delete marker first. Through the receiver's
// refusal, the processor's processing and the CI lane's delete of a pending body once its copy is
// acknowledged, then through the one delete (internal/intake/bodies): stopped between its two
// purges and made again, run while a later put writes the same name, and run on a full pending
// body store. After each, it reads the store's chunk and meta subjects, and it records each purge
// and each meta record written.
func TestADeleteIsTwoPurgesAndLeavesNothing(t *testing.T) {
	t.Parallel()

	t.Run("the receiver's refusal", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		calls := recordObjectCalls(t, rig, bus.IntakeBodiesBucket)
		d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000001201"))
		requireAnswered(t, http.StatusServiceUnavailable, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{Store: refusing(receiver.ErrStoreFull)}), d), "the delivery the stream refuses")
		metaPrefix := "$O." + bus.IntakeBodiesBucket + ".M."
		name := testwait.Until(t, "the receiver's purge of its object's meta subject", func() (string, bool) {
			calls.mu.Lock()
			defer calls.mu.Unlock()
			for _, purge := range calls.purges {
				if raw, err := base64.URLEncoding.DecodeString(strings.TrimPrefix(purge.Subject, metaPrefix)); err == nil && strings.HasPrefix(purge.Subject, metaPrefix) {
					return string(raw), true
				}
			}
			return "", false
		})
		requireObjectOf(t, name, d)
		calls.awaitTwoPurges(t, bus.IntakeBodiesBucket, name)
		require.Empty(t, objectSubjects(t, rig, bus.IntakeBodiesBucket))
	})

	t.Run("the processor's processing", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		calls := recordObjectCalls(t, rig, bus.IntakeBodiesBucket)
		d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000001202"))
		requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the large delivery")
		name := awaitObjects(t, rig, 1)[0]
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitAcknowledged(t, rig)
		awaitObjects(t, rig, 0)
		calls.awaitTwoPurges(t, bus.IntakeBodiesBucket, name)
		require.Empty(t, objectSubjects(t, rig, bus.IntakeBodiesBucket))
	})

	t.Run("a pending body deleted once its copy is acknowledged", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		calls := recordObjectCalls(t, rig, bus.IntakeCIPendingBodiesBucket)
		lane := startFailedLane(t, rig, "")
		d := large(t, ciDelivery(t, "a1d2c3e4-0000-4000-8000-000000001203"))
		requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the large delivery")
		awaitAcknowledged(t, rig)
		name := awaitPendingBodies(t, rig, 1)[0]
		lane.repairAndProbe(t)
		awaitCopies(t, rig, 0)
		calls.awaitTwoPurges(t, bus.IntakeCIPendingBodiesBucket, name)
		require.Empty(t, objectSubjects(t, rig, bus.IntakeCIPendingBodiesBucket))
	})

	t.Run("the reclaim", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		calls := recordObjectCalls(t, rig, bus.IntakeBodiesBucket)
		d := putOrphan(t, rig, "reclaim delete", "first")
		clk := clocktest.New(time.Now())
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, p, 0)
		clk.Advance(processor.ReclaimAge)
		reclaimPass(t, p, 1)
		calls.awaitTwoPurges(t, bus.IntakeBodiesBucket, d.Object)
		require.Empty(t, objectSubjects(t, rig, bus.IntakeBodiesBucket))
	})

	t.Run("the reclaim removes a delete marker and its remaining chunks", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		d := putOrphan(t, rig, "old delete marker", "first")
		meta, err := rig.JS.GetLastMsg("OBJ_"+bus.IntakeBodiesBucket, metaSubject(bus.IntakeBodiesBucket, d.Object))
		require.NoError(t, err)
		var info natsgo.ObjectInfo
		require.NoError(t, json.Unmarshal(meta.Data, &info))
		info.Deleted = true
		data, err := json.Marshal(info)
		require.NoError(t, err)
		_, err = rig.JS.Publish(meta.Subject, data)
		require.NoError(t, err)
		calls := recordObjectCalls(t, rig, bus.IntakeBodiesBucket)
		p := rig.NewProcessor(t, proctest.ProcessorSetup{})
		reclaimPass(t, p, 1)
		calls.awaitTwoPurges(t, bus.IntakeBodiesBucket, d.Object)
		require.Empty(t, objectSubjects(t, rig, bus.IntakeBodiesBucket))
	})

	t.Run("a delete stopped between its two purges, then made again", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		calls := recordObjectCalls(t, rig, bus.IntakeBodiesBucket)
		name := objectName("stopped")
		stopped := errors.New("the delete stopped between its two purges")
		hooked, err := bodies.Open(purgeHook{JetStreamContext: rig.JS, before: func(request *natsgo.StreamPurgeRequest) error {
			if request.Subject == metaSubject(bus.IntakeBodiesBucket, name) {
				return stopped
			}
			return nil
		}}, bus.IntakeBodiesBucket)
		require.NoError(t, err)
		require.NoError(t, hooked.Put(t.Context(), name, largeBody('s')))
		require.ErrorIs(t, hooked.Delete(t.Context(), name), stopped)
		left := objectSubjects(t, rig, bus.IntakeBodiesBucket)
		require.Equal(t, map[string]uint64{metaSubject(bus.IntakeBodiesBucket, name): 1}, left, "a delete stopped after its first purge leaves its meta record alone")
		clk := clocktest.New(time.Now())
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, p, 0)
		clk.Advance(processor.ReclaimAge)
		reclaimPass(t, p, 1)
		calls.awaitTwoPurges(t, bus.IntakeBodiesBucket, name)
		require.Empty(t, objectSubjects(t, rig, bus.IntakeBodiesBucket))
	})

	t.Run("a later put under the same name during the delete keeps its meta record and its chunks", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		calls := recordObjectCalls(t, rig, bus.IntakeBodiesBucket)
		name := objectName("later")
		store, err := bodies.Open(rig.JS, bus.IntakeBodiesBucket)
		require.NoError(t, err)
		later := largeBody('l')
		var once sync.Once
		hooked, err := bodies.Open(purgeHook{JetStreamContext: rig.JS, before: func(request *natsgo.StreamPurgeRequest) error {
			var putErr error
			if request.Subject == metaSubject(bus.IntakeBodiesBucket, name) {
				once.Do(func() { putErr = store.Put(t.Context(), name, later) })
			}
			return putErr
		}}, bus.IntakeBodiesBucket)
		require.NoError(t, err)
		require.NoError(t, hooked.Put(t.Context(), name, largeBody('e')))
		require.NoError(t, hooked.Delete(t.Context(), name))
		calls.awaitTwoPurges(t, bus.IntakeBodiesBucket, name)
		left := objectSubjects(t, rig, bus.IntakeBodiesBucket)
		require.Equal(t, uint64(1), left[metaSubject(bus.IntakeBodiesBucket, name)], "the later put's meta record went with the earlier object's")
		result, err := store.Objects().Get(name)
		require.NoError(t, err, "the later put's object does not read back")
		body, err := io.ReadAll(result)
		require.NoError(t, err)
		require.NoError(t, result.Close())
		require.True(t, bytes.Equal(later, body), "the later put's object does not read back whole")
	})

	t.Run("a delete on a full pending body store", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t, intaketest.PendingBodiesLimit(2<<20))
		calls := recordObjectCalls(t, rig, bus.IntakeCIPendingBodiesBucket)
		store, err := bodies.Open(rig.JS, bus.IntakeCIPendingBodiesBucket)
		require.NoError(t, err)
		var put []string
		for i := 0; ; i++ {
			name := objectName("pending"+string(rune('a'+i))) + ".copy"
			if err := store.Put(t.Context(), name, largeBody(byte('a'+i))); err != nil {
				require.Less(t, i, 10, "the pending body store never filled: %v", err)
				break
			}
			put = append(put, name)
		}
		require.NotEmpty(t, put, "no pending body fit the store")
		require.NoError(t, store.Delete(t.Context(), put[0]), "a delete on a full pending body store")
		calls.awaitTwoPurges(t, bus.IntakeCIPendingBodiesBucket, put[0])
		for subject := range objectSubjects(t, rig, bus.IntakeCIPendingBodiesBucket) {
			require.NotEqual(t, metaSubject(bus.IntakeCIPendingBodiesBucket, put[0]), subject, "the deleted pending body's meta record is left")
		}
		_, err = store.Objects().GetInfo(put[0])
		require.ErrorIs(t, err, natsgo.ErrObjectNotFound)
	})
}
