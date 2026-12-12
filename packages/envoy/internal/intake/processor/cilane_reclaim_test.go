//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pendingOrphan is a large stored delivery of sender and attempt, of a CI kind from the configured
// App, and the pending body of its copy copyID, put with no copy stored, as a copy write that did
// not finish leaves it.
func pendingOrphan(t *testing.T, rig *proctest.Rig, sender, attempt, copyID string) (delivery.Delivery, string) {
	t.Helper()
	d := intaketest.Delivery(delivery.GitHub, sender, large(t, ciDelivery(t, sender)).body)
	d.Attempt, d.Event, d.Hook = attempt, twoEnvelopesEvent, intaketest.FirstAppHookID
	d.Object = delivery.ObjectName(intaketest.Identity(t, d.Route, d.SenderID, d.Digest), d.Attempt)
	name := pending.BodyName(d.Object, copyID)
	store, err := bodies.Open(rig.JS, bus.IntakeCIPendingBodiesBucket)
	require.NoError(t, err)
	require.NoError(t, store.Put(t.Context(), name, d.Body))
	return d, name
}

// storeCopy stores the copy copyID of d, naming its pending body name, as the processor writes a
// copy: d's message of the delivery stream, but for NATS's own headers, on the copy's own subject.
func storeCopy(t testing.TB, js natsgo.JetStreamContext, d delivery.Delivery, copyID, name string) {
	t.Helper()
	_, err := js.PublishMsg(copyMessageOf(t, d, copyID, name), natsgo.ExpectStream(bus.IntakeCIPendingStream))
	require.NoError(t, err)
}

// requirePendingBody requires that the pending body name reads back whole as body.
func requirePendingBody(t *testing.T, rig *proctest.Rig, name string, body []byte) {
	t.Helper()
	store, err := rig.JS.ObjectStore(bus.IntakeCIPendingBodiesBucket)
	require.NoError(t, err)
	held, err := store.GetBytes(name, natsgo.Context(t.Context()))
	require.NoError(t, err, "the pending body %s went", name)
	require.Equal(t, body, held, "the pending body %s does not read back whole", name)
}

// A pending body that no pending copy names is deleted once this process first listed it at
// least an hour before, and only through the pending fence (R20, as R7 says for the body store):
// while the processor runs, at most 1 hour and 2 minutes after its put, and for a body put before
// a restart within an hour and a minute of that start. A body a copy names stays, the copy
// judged by its own subject, so two copies of one attempt keep their two bodies. A fence that
// answers a wrong last sequence, no answer or a refusal keeps the body; a copy stored after its
// fence, from a write that timed out, finds its body gone and is the gap body_absent, logged at
// ERROR and acknowledged. Its row stale pending leader runs on a three-server cluster whose routes
// go through the test's own proxies.
func TestAPendingBodyThatNoCopyNamesIsReclaimedAfterAnHour(t *testing.T) {
	// Not parallel, nor the test itself: the row stale pending leader runs a three-server cluster
	// of its own, which must not run beside another test's cluster
	// (TestAnObjectThatNoDeliveryNamesIsReclaimedAfterAnHour's) or the parallel rows below, since
	// two at once under GOMAXPROCS=2 starve each other's elections. A test that is not parallel runs
	// before every parallel test of the binary resumes.
	t.Run("stale pending leader", stalePendingLeader)

	for _, row := range []struct {
		name    string
		stopped time.Duration
	}{
		{"put just after a pass of the reclaim", 0},
		{"processor stopped for part of the body's hour", 30 * time.Minute},
		{"processor stopped until 2 hours after the put", 2 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			clk := clocktest.New(time.Now())
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
			reclaimPending(t, p, 0)
			d, name := pendingOrphan(t, rig, "pending orphan", "first", "copy")
			if row.stopped > 0 {
				clk.Advance(row.stopped)
				p = rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
			} else {
				clk.Advance(time.Minute)
			}
			reclaimPending(t, p, 0)
			for range 59 {
				clk.Advance(time.Minute)
				reclaimPending(t, p, 0)
			}
			requirePendingBody(t, rig, name, d.Body)
			clk.Advance(time.Minute)
			reclaimPending(t, p, 1)
			require.Empty(t, objectSubjects(t, rig, bus.IntakeCIPendingBodiesBucket))
		})
	}

	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		d, name := pendingOrphan(t, rig, "pending restart", "first", "copy")
		first := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPending(t, first, 0)
		clk.Advance(processor.ReclaimAge - time.Minute)
		second := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPending(t, second, 0)
		clk.Advance(processor.ReclaimAge - time.Nanosecond)
		reclaimPending(t, second, 0)
		requirePendingBody(t, rig, name, d.Body)
		clk.Advance(time.Nanosecond)
		reclaimPending(t, second, 1)
	})

	t.Run("a copy names it", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		d, name := pendingOrphan(t, rig, "pending named", "first", "copy")
		storeCopy(t, rig.JS, d, "copy", name)
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPending(t, p, 0)
		clk.Advance(2 * processor.ReclaimAge)
		reclaimPending(t, p, 0)
		requirePendingBody(t, rig, name, d.Body)
	})

	t.Run("two copies", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		first, firstName := pendingOrphan(t, rig, "pending two copies", "stored", "one")
		second, secondName := pendingOrphan(t, rig, "pending two copies", "stored", "two")
		_, orphan := pendingOrphan(t, rig, "pending two copies", "stored", "three")
		storeCopy(t, rig.JS, first, "one", firstName)
		storeCopy(t, rig.JS, second, "two", secondName)
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPending(t, p, 0)
		clk.Advance(processor.ReclaimAge)
		reclaimPending(t, p, 1)
		requirePendingBody(t, rig, firstName, first.Body)
		requirePendingBody(t, rig, secondName, second.Body)
		require.NotContains(t, objectNames(t, rig, bus.IntakeCIPendingBodiesBucket), orphan)
	})

	t.Run("late copy", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		d, name := pendingOrphan(t, rig, "pending late copy", "first", "copy")
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPending(t, p, 0)
		clk.Advance(processor.ReclaimAge)
		reclaimPending(t, p, 1)
		storeCopy(t, rig.JS, d, "copy", name)
		running := rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitCopies(t, rig, 0)
		requireGap(t, rig, running.Metrics, d.SenderID, pending.BodyAbsent, "ERROR")
		require.Empty(t, ciMessagesOf(t, rig, d.SenderID), "a copy with its body gone was published")
	})

	t.Run("fences", func(t *testing.T) {
		for _, fault := range []string{"wrong last sequence", "no answer", "refusal"} {
			t.Run(fault, func(t *testing.T) {
				t.Parallel()
				rig := stateRig(t)
				clk := clocktest.New(time.Now())
				d, name := pendingOrphan(t, rig, "pending fences", "first", "copy")
				proxy := proctest.StartWireProxy(t, rig.URL)
				p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
				reclaimPending(t, p, 0)
				clk.Advance(processor.ReclaimAge)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				called := make(chan struct{}, 1)
				mutation := make(chan error, 1)
				proxy.Set(func(msg *natsgo.Msg) bool {
					if msg.Subject != bus.IntakeCIPendingFenceSubject {
						return true
					}
					called <- struct{}{}
					switch fault {
					case "no answer":
						cancel()
						return false
					case "wrong last sequence":
						_, err := rig.JS.PublishMsg(copyMessageOf(t, d, "copy", name), natsgo.ExpectStream(bus.IntakeCIPendingStream))
						mutation <- err
					case "refusal":
						info, err := rig.JS.StreamInfo(bus.IntakeCIPendingStream)
						if err == nil {
							config := info.Config
							config.MaxMsgSize = 1
							_, err = rig.JS.UpdateStream(&config)
						}
						mutation <- err
					}
					return true
				}, nil)
				deleted, err := p.ReclaimPending(ctx)
				require.Error(t, err)
				require.Zero(t, deleted)
				testwait.Receive(t, "the pending fence", called)
				if fault != "no answer" {
					require.NoError(t, testwait.Receive(t, "the concurrent store change", mutation))
				}
				proxy.Set(nil, nil)
				requirePendingBody(t, rig, name, d.Body)
			})
		}
		t.Run("the fence guards the copy's own subject from sequence 0", func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			clk := clocktest.New(time.Now())
			d, _ := pendingOrphan(t, rig, "pending fence subject", "first", "copy")
			proxy := proctest.StartWireProxy(t, rig.URL)
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
			reclaimPending(t, p, 0)
			clk.Advance(processor.ReclaimAge)
			var mu sync.Mutex
			var fences []*natsgo.Msg
			proxy.Set(func(msg *natsgo.Msg) bool {
				if msg.Subject == bus.IntakeCIPendingFenceSubject {
					mu.Lock()
					fences = append(fences, msg)
					mu.Unlock()
				}
				return true
			}, nil)
			reclaimPending(t, p, 1)
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, fences, 1)
			require.Equal(t, "0", fences[0].Header.Get(natsgo.ExpectedLastSubjSeqHdr))
			require.Equal(t, pending.Subject(intaketest.Identity(t, d.Route, d.SenderID, d.Digest).Token(), d.Attempt, "copy"), fences[0].Header.Get("Nats-Expected-Last-Subject-Sequence-Subject"))
			require.Empty(t, pendingCopies(t, rig), "interest retention must discard the pending fence")
		})
	})
}

// copyMessageOf is the copy copyID of d naming name, as storeCopy stores it.
func copyMessageOf(t testing.TB, d delivery.Delivery, copyID, name string) *natsgo.Msg {
	t.Helper()
	msg, err := d.Message()
	require.NoError(t, err)
	header := natsgo.Header{}
	for key, values := range msg.Header {
		if !strings.HasPrefix(key, "Nats-") {
			header[key] = values
		}
	}
	header.Set(pending.BodyHeader, name)
	return &natsgo.Msg{Subject: pending.Subject(intaketest.Identity(t, d.Route, d.SenderID, d.Digest).Token(), d.Attempt, copyID), Header: header, Data: msg.Data}
}

// stalePendingLeader is the row stale pending leader: a copy is stored by the majority after the
// reclaim's pass reads the pending stream from its former leader, cut from the other two servers
// while the processor's one connection stays on it, and that former leader answers the copy absent.
// The reclaim's fence cannot commit there, so the body stays and reads back whole.
func stalePendingLeader(t *testing.T) {
	cluster := proctest.StartCutRouteCluster(t)
	rig := proctest.NewRigOn(t, cluster.URL(1), 3)
	moveReclaimLeader(t, rig, bus.IntakeCIPendingStream, 0)
	moveReclaimLeader(t, rig, "OBJ_"+bus.IntakeCIPendingBodiesBucket, 2)
	clk := clocktest.New(time.Now())
	d, name := pendingOrphan(t, rig, "former pending leader", "first", "copy")
	proxy := proctest.StartWireProxy(t, cluster.URL(0))
	p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
	require.Equal(t, 1, proxy.Connections())
	reclaimPending(t, p, 0)
	clk.Advance(processor.ReclaimAge)

	copyRead := "$JS.API.STREAM.MSG.GET." + bus.IntakeCIPendingStream
	listed, releaseRead := make(chan struct{}), make(chan struct{})
	answers := make(chan []byte, 1)
	var restored sync.Once
	proxy.Set(func(msg *natsgo.Msg) bool {
		if msg.Subject == copyRead {
			close(listed)
			select {
			case <-releaseRead:
			case <-t.Context().Done():
			}
		}
		if msg.Subject == bus.IntakeCIPendingFenceSubject || strings.HasPrefix(msg.Subject, "$JS.API.STREAM.MSG.GET.OBJ_") {
			select {
			case answer := <-answers:
				answers <- answer
				restored.Do(cluster.Restore)
			default:
			}
		}
		return true
	}, func(request *natsgo.Msg, response []byte) {
		if request.Subject == copyRead {
			answers <- append([]byte(nil), response...)
		}
	})
	type result struct {
		deleted int
		err     error
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	go func() { n, err := p.ReclaimPending(ctx); done <- result{n, err} }()
	testwait.Receive(t, "the mature reclaim to finish its listing of pending bodies", listed)
	require.True(t, cluster.Servers[0].JetStreamIsStreamLeader("$G", bus.IntakeCIPendingStream))
	releaseRaft := proctest.HoldRaftViews(t, cluster.Servers[0], bus.IntakeCIPendingStream)
	cluster.Isolate(t, 0)
	testnats.AwaitStreamLeader(t, rig.JS, bus.IntakeCIPendingStream, "reclaim-0")
	storeCopy(t, rig.JS, d, "copy", name)
	close(releaseRead)
	got := testwait.Receive(t, "the reclaim's fenced decision", done)
	require.Error(t, got.err, "a former leader cannot grant a committed fence on its stale view")
	require.Zero(t, got.deleted)
	answer := testwait.Receive(t, "the former leader's actual message-get answer", answers)
	var response struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(answer, &response))
	require.Equal(t, 404, response.Error.Code, "the former leader must really answer the copy absent: %s", answer)
	require.Equal(t, 1, proxy.Connections(), "the processor reconnected instead of staying with the former leader")
	proxy.Set(nil, nil)
	releaseRaft()
	cluster.Restore()
	cluster.AwaitReady(t)
	for _, stream := range []string{"OBJ_" + bus.IntakeCIPendingBodiesBucket, bus.IntakeCIPendingStream} {
		testnats.AwaitSettledStream(t, rig.JS, stream)
	}
	testwait.Until(t, "JetStream to serve the pending body store once the routes are restored", func() (string, bool) {
		store, err := rig.JS.ObjectStore(bus.IntakeCIPendingBodiesBucket)
		if err == nil {
			_, err = store.GetInfo(name)
		}
		var refused natsgo.JetStreamError
		unavailable := errors.As(err, &refused) && refused.APIError() != nil && refused.APIError().ErrorCode == natsgo.JSErrCodeJetStreamNotAvailable
		waiting := unavailable || errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, context.DeadlineExceeded)
		return fmt.Sprint(err), !waiting
	})
	requirePendingBody(t, rig, name, d.Body)
	require.Len(t, copiesOf(t, rig, d.SenderID), 1, "the copy the majority stored is gone")
}
