//go:build unix

package processor_test

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stopSlackReceiverBeforePublish stops a Slack receiver after its object put
// succeeds and before delivery publication, leaving one unreferenced body object.
func stopSlackReceiverBeforePublish(t *testing.T, rig *proctest.Rig, body []byte, at time.Time) string {
	t.Helper()
	entered := make(chan struct{})
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	killed := rig.StartReceiver(t, intaketest.ReceiverSetup{
		SlackBound: 10 * time.Second,
		Store: func(under receiver.Store) receiver.Store {
			return blockingStore{Store: under, publish: func(context.Context, *natsgo.Msg, receiver.Store) (bool, error) {
				close(entered)
				<-ended
				return false, context.Canceled
			}}
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		select {
		case <-entered:
			cancel()
		case <-ended:
		}
	}()
	req := intaketest.SlackRequest(t, killed.URL(t, delivery.Slack), body, at).WithContext(ctx)
	require.Zero(t, intaketest.Send(t, req))
	require.Zero(t, rig.Stored(t))
	return awaitObjects(t, rig, 1)[0]
}

func bodyTokenReclaimRows(t *testing.T) {
	t.Run("receiver stop orphan and backlog counterpart", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now().UTC())
		orphanBody := bodyReceiptObject(true)
		backlogBody := append([]byte(" "), orphanBody...)
		// Stop the receiver after its object put and before delivery storage.
		orphanName := stopSlackReceiverBeforePublish(t, rig, orphanBody, clk.Now())
		require.True(t, strings.HasPrefix(orphanName, "slack."+bodyReceiptToken(orphanBody)+"."))
		// Backlog counterpart is stored completely while the processor is down.
		requireStored(t, sendSlack(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), backlogBody, clk.Now()), "backlog body-token object")
		var backlogName string
		for _, name := range awaitObjects(t, rig, 2) {
			if name != orphanName {
				backlogName = name
			}
		}
		require.NotEmpty(t, backlogName)
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		// First listing observes both; neither is old enough yet.
		reclaimPass(t, p, 0)
		// NamesObject on the absent Slack body-token held key returns absence
		// at revision 0 without an invalid-token ERROR.
		key := "slack." + bodyReceiptToken(orphanBody)
		named, rev, err := processor.HeldStoreForTest(p.Processor).NamesObject(t.Context(), key, orphanName)
		require.NoError(t, err)
		require.False(t, named)
		require.Zero(t, rev)
		clk.Advance(processor.ReclaimAge)
		reclaimPass(t, p, 1)
		require.Equal(t, []string{backlogName}, rig.Objects(t))
		require.Equal(t, backlogBody, readObject(t, rig, backlogName))
		for _, line := range logtest.JSONLines(t, rig.Logs.String()) {
			require.NotEqual(t, "ERROR", line["level"], "absent valid body-token key logged ERROR: %v", line)
		}
	})

	for _, deleted := range []bool{false, true} {
		name := "body-token fence capture/never-present key"
		if deleted {
			name = "body-token fence capture/deleted key"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			clk := clocktest.New(time.Now().UTC())
			body := bodyReceiptObject(true)
			orphan := stopSlackReceiverBeforePublish(t, rig, body, clk.Now())
			parts := strings.Split(orphan, ".")
			require.Len(t, parts, 4)
			token, attempt := parts[1], parts[3]
			require.Equal(t, bodyReceiptToken(body), token)
			heldKey := "slack." + token
			var wantRev uint64
			if deleted {
				kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
				require.NoError(t, err)
				_, err = kv.Put(heldKey, []byte("old"))
				require.NoError(t, err)
				require.NoError(t, kv.Delete(heldKey))
				marker, err := rig.JS.GetLastMsg("KV_"+bus.IntakeHeldBucket, "$KV."+bus.IntakeHeldBucket+"."+heldKey)
				require.NoError(t, err)
				wantRev = marker.Sequence
				require.Positive(t, wantRev)
			}
			proxy := proctest.StartWireProxy(t, rig.URL)
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
			reclaimPass(t, p, 0)
			clk.Advance(processor.ReclaimAge)
			type capture struct {
				req *natsgo.Msg
				ack natsgo.PubAck
			}
			var mu sync.Mutex
			var got []capture
			proxy.Set(nil, func(request *natsgo.Msg, reply []byte) {
				if request.Subject == bus.IntakeDeliveryFenceSubject || request.Subject == "$KV."+bus.IntakeHeldBucket+"."+bus.IntakeHeldFenceKey {
					var ack natsgo.PubAck
					require.NoError(t, json.Unmarshal(reply, &ack))
					mu.Lock()
					got = append(got, capture{req: request, ack: ack})
					mu.Unlock()
				}
			})
			reclaimPass(t, p, 1)
			proxy.Set(nil, nil)
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, got, 2)
			require.Equal(t, bus.IntakeDeliveryFenceSubject, got[0].req.Subject)
			require.Equal(t, "0", got[0].req.Header.Get(natsgo.ExpectedLastSubjSeqHdr))
			require.Equal(t, bus.IntakeDeliverySubjects+".slack."+token+"."+attempt, got[0].req.Header.Get("Nats-Expected-Last-Subject-Sequence-Subject"))
			require.Equal(t, bus.IntakeDeliveriesStream, got[0].ack.Stream)
			require.Positive(t, got[0].ack.Sequence)
			require.Equal(t, "$KV."+bus.IntakeHeldBucket+"."+bus.IntakeHeldFenceKey, got[1].req.Subject)
			require.Equal(t, fmt.Sprint(wantRev), got[1].req.Header.Get(natsgo.ExpectedLastSubjSeqHdr))
			require.Equal(t, "$KV."+bus.IntakeHeldBucket+"."+heldKey, got[1].req.Header.Get("Nats-Expected-Last-Subject-Sequence-Subject"))
			require.Equal(t, "KV_"+bus.IntakeHeldBucket, got[1].ack.Stream)
			require.Positive(t, got[1].ack.Sequence)
			require.Empty(t, rig.Objects(t))
		})
	}

	t.Run("body-token held wrong last sequence keeps object", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now().UTC())
		body := bodyReceiptObject(true)
		orphan := stopSlackReceiverBeforePublish(t, rig, body, clk.Now())
		heldKey := "slack." + bodyReceiptToken(body)
		proxy := proctest.StartWireProxy(t, rig.URL)
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
		reclaimPass(t, p, 0)
		clk.Advance(processor.ReclaimAge)
		called := make(chan struct{}, 1)
		mutation := make(chan error, 1)
		proxy.Set(func(msg *natsgo.Msg) bool {
			if msg.Subject != "$KV."+bus.IntakeHeldBucket+"."+bus.IntakeHeldFenceKey {
				return true
			}
			called <- struct{}{}
			kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
			if err == nil {
				_, err = kv.Put(heldKey, []byte("concurrent record"))
			}
			mutation <- err
			return true
		}, nil)
		deleted, err := p.Reclaim(t.Context())
		require.Error(t, err)
		require.Zero(t, deleted)
		testwait.Receive(t, "held fence", called)
		require.NoError(t, testwait.Receive(t, "concurrent put", mutation))
		proxy.Set(nil, nil)
		require.Equal(t, body, readObject(t, rig, orphan))
	})

	for _, bodyVariant := range []bool{false, true} {
		for _, kind := range []string{"undecodable", "identity mismatch"} {
			label := "supplied"
			if bodyVariant {
				label = "body-token"
			}
			t.Run("corrupt held value/"+label+"/"+kind, func(t *testing.T) {
				t.Parallel()
				rig := stateRig(t)
				clk := clocktest.New(time.Now().UTC())
				var orphan string
				var heldKey string
				var body []byte
				if bodyVariant {
					body = bodyReceiptObject(true)
					orphan = stopSlackReceiverBeforePublish(t, rig, body, clk.Now())
					heldKey = "slack." + bodyReceiptToken(body)
				} else {
					d := putOrphan(t, rig, "corrupt-held-"+kind, "attempt")
					orphan, body = d.Object, d.Body
					heldKey = held.Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest))
				}
				// Inject invalid held bytes ONLY via provisioning admin connection.
				kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
				require.NoError(t, err)
				value := []byte("not valid gob bytes")
				if kind == "identity mismatch" {
					other := intaketest.Delivery(delivery.GitHub, "mismatched-sender", []byte(`{}`))
					var encoded bytes.Buffer
					require.NoError(t, gob.NewEncoder(&encoded).Encode(held.Record{Delivery: other, Reason: held.ReasonRefused}))
					value = encoded.Bytes()
				}
				_, err = kv.Put(heldKey, value)
				require.NoError(t, err)
				p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
				reclaimPass(t, p, 0)
				clk.Advance(processor.ReclaimAge)
				named, rev, err := processor.HeldStoreForTest(p.Processor).NamesObject(t.Context(), heldKey, orphan)
				require.Error(t, err)
				require.False(t, named)
				require.Zero(t, rev)
				deleted, err := p.Reclaim(t.Context())
				require.Error(t, err)
				require.Zero(t, deleted)
				require.Equal(t, body, readObject(t, rig, orphan))
			})
		}
	}

	t.Run("late body-token delivery counts body_absent with token log", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now().UTC())
		body := bodyReceiptObject(true)
		d := intaketest.Delivery(delivery.Slack, "", body)
		// Store the delivery AFTER its object is already gone (as after a fence).
		storeAttempt(t, rig, d)
		p := rig.StartProcessor(t, proctest.ProcessorSetup{Clock: clk})
		awaitAcknowledged(t, rig)
		awaitCount(t, p.Metrics, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.BodyAbsent}, 1)
		lines := intaketest.LinesOf(t, rig.Logs, "intake delivery body absent")
		require.Len(t, lines, 1)
		require.Equal(t, "ERROR", lines[0]["level"])
		require.Equal(t, bodyReceiptToken(body), lines[0]["delivery"])
		require.Equal(t, d.Object, lines[0]["object"])
	})
}
