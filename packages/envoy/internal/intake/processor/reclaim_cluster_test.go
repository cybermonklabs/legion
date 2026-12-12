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
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func moveReclaimLeader(t *testing.T, rig *proctest.Rig, stream string, member int) {
	t.Helper()
	want := fmt.Sprintf("reclaim-%d", member)
	request, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": want}})
	require.NoError(t, err)
	testwait.Until(t, stream+" led by "+want, func() (string, bool) {
		info, err := rig.JS.StreamInfo(stream, natsgo.MaxWait(250*time.Millisecond))
		if err != nil {
			return err.Error(), false
		}
		if info.Cluster != nil && info.Cluster.Leader == want {
			return want, true
		}
		_, _ = rig.Conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, request, 250*time.Millisecond)
		return fmt.Sprint(info.Cluster), false
	})
}

func staleReclaimLeader(t *testing.T, heldLeader bool) {
	cluster := proctest.StartCutRouteCluster(t)
	rig := proctest.NewRigOn(t, cluster.URL(1), 3)
	moveReclaimLeader(t, rig, "KV_"+bus.IntakeHeldBucket, 0)
	deliveryLeader := 0
	if heldLeader {
		deliveryLeader = 1
	}
	moveReclaimLeader(t, rig, bus.IntakeDeliveriesStream, deliveryLeader)
	moveReclaimLeader(t, rig, "OBJ_"+bus.IntakeBodiesBucket, 2)
	clk := clocktest.New(time.Now())
	d := putOrphan(t, rig, "former leader", "first")
	if heldLeader {
		storeAttempt(t, rig, d)
	}
	var probeJS natsgo.JetStreamContext
	if heldLeader {
		probe := testnats.Connect(t, cluster.URL(0))
		t.Cleanup(probe.Close)
		var err error
		probeJS, err = probe.JetStream(natsgo.MaxWait(250 * time.Millisecond))
		require.NoError(t, err)
	}
	proxy := proctest.StartWireProxy(t, cluster.URL(0))
	p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
	require.Equal(t, 1, proxy.Connections())
	reclaimPass(t, p, 0)
	clk.Advance(processor.ReclaimAge)

	deliveryRead := "$JS.API.STREAM.MSG.GET." + bus.IntakeDeliveriesStream
	staleStream := bus.IntakeDeliveriesStream
	if heldLeader {
		staleStream = "KV_" + bus.IntakeHeldBucket
	}
	staleRead := "$JS.API.STREAM.MSG.GET." + staleStream
	listed, releaseRead := make(chan struct{}), make(chan struct{})
	answers := make(chan []byte, 1)
	var restored sync.Once
	var callsMu sync.Mutex
	var calls []string
	proxy.Set(func(msg *natsgo.Msg) bool {
		callsMu.Lock()
		calls = append(calls, msg.Subject)
		callsMu.Unlock()
		if msg.Subject == deliveryRead {
			close(listed)
			select {
			case <-releaseRead:
			case <-t.Context().Done():
			}
		}
		if msg.Subject == bus.IntakeDeliveryFenceSubject || msg.Subject == "$KV."+bus.IntakeHeldBucket+"."+bus.IntakeHeldFenceKey || strings.HasPrefix(msg.Subject, "$JS.API.STREAM.MSG.GET.OBJ_") {
			select {
			case answer := <-answers:
				answers <- answer
				restored.Do(cluster.Restore)
			default:
			}
		}
		return true
	}, func(request *natsgo.Msg, response []byte) {
		if heldLeader && request.Subject == deliveryRead {
			// This real delivery read was routed to its current leader,
			// after the held write and acknowledgement. Cut the routes
			// before the next request, the old held leader's read.
			cluster.Isolate(t, 0)
		}
		if request.Subject == staleRead {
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
	go func() { n, err := p.Reclaim(ctx); done <- result{n, err} }()
	// List's ordered consumer belongs to the object store, not the
	// delivery stream. Finish it while metadata is healthy, before the
	// partition: the thing being tested is the subsequent record reads.
	testwait.Receive(t, "the mature reclaim to finish its object listing", listed)
	require.True(t, cluster.Servers[0].JetStreamIsStreamLeader("$G", staleStream))
	releaseRaft := proctest.HoldRaftViews(t, cluster.Servers[0], "KV_"+bus.IntakeHeldBucket, bus.IntakeDeliveriesStream)
	cluster.Isolate(t, 0)
	if heldLeader {
		testnats.AwaitStreamLeader(t, rig.JS, "KV_"+bus.IntakeHeldBucket, "reclaim-0")
		// The delivery has waited in its backlog for the whole hour. A
		// second processor now holds it before acknowledging it.
		holdAttempt(t, rig, d)
		sub, err := rig.JS.PullSubscribe(delivery.Filter(d.Route), delivery.Durable(d.Route), natsgo.Bind(bus.IntakeDeliveriesStream, delivery.Durable(d.Route)))
		require.NoError(t, err)
		defer sub.Unsubscribe()
		msgs, err := sub.Fetch(1, natsgo.Context(t.Context()))
		require.NoError(t, err)
		require.Len(t, msgs, 1)
		require.NoError(t, msgs[0].AckSync(natsgo.Context(t.Context())))
		cluster.Restore()
		testwait.Until(t, "the old held leader to route the acknowledged delivery's read", func() (string, bool) {
			_, err := probeJS.GetLastMsg(bus.IntakeDeliveriesStream, delivery.Subject(intaketest.Identity(t, d.Route, d.SenderID, d.Digest), d.Attempt))
			return fmt.Sprint(err), errors.Is(err, natsgo.ErrMsgNotFound)
		})
	} else {
		testnats.AwaitStreamLeader(t, rig.JS, bus.IntakeDeliveriesStream, "reclaim-0")
		storeAttempt(t, rig, d)
	}
	close(releaseRead)
	got := testwait.Receive(t, "the reclaim's fenced decision", done)
	callsMu.Lock()
	t.Logf("reclaim result: deleted=%d error=%v; requests=%v", got.deleted, got.err, calls)
	callsMu.Unlock()
	require.Error(t, got.err, "a former leader cannot grant a committed fence on its stale view")
	require.Zero(t, got.deleted)
	answer := testwait.Receive(t, "the former leader's actual message-get answer", answers)
	var response struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(answer, &response))
	require.Equal(t, 404, response.Error.Code, "the former leader must really answer the record absent: %s", answer)
	require.True(t, cluster.Servers[0].JetStreamIsStreamLeader("$G", staleStream))
	require.Equal(t, 1, proxy.Connections(), "the processor reconnected instead of staying with the former leader")
	t.Logf("former leader reclaim-0 answered %s absent while the majority held the record; reclaim deleted %d", staleStream, got.deleted)
	proxy.Set(nil, nil)
	releaseRaft()
	cluster.Restore()
	cluster.AwaitReady(t)
	for _, stream := range []string{"OBJ_" + bus.IntakeBodiesBucket, "KV_" + bus.IntakeHeldBucket, bus.IntakeDeliveriesStream} {
		testnats.AwaitSettledStream(t, rig.JS, stream)
	}
	objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
	require.NoError(t, err)
	testwait.Until(t, "JetStream to serve the body store once the routes are restored", func() (string, bool) {
		_, err := objects.GetInfo(d.Object)
		var refused natsgo.JetStreamError
		unavailable := errors.As(err, &refused) && refused.APIError() != nil && refused.APIError().ErrorCode == natsgo.JSErrCodeJetStreamNotAvailable
		waiting := unavailable || errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, context.DeadlineExceeded)
		return fmt.Sprint(err), !waiting
	})
	requireBody(t, rig, d)
	if heldLeader {
		records, err := p.HeldRecords(t.Context())
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.Equal(t, d.Object, records[0].Delivery.Object)
		require.Contains(t, rig.HeldKeys(t), held.Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest)))
	} else {
		require.Equal(t, uint64(1), rig.Stored(t), "the delivery must still wait in its backlog")
	}
}
