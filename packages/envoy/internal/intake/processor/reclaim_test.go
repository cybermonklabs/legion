//go:build unix

package processor_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// putOrphan is an attempt stopped after PutBytes was acknowledged and before its
// delivery was published. It uses the same body, name and headers as a receiver.
func putOrphan(t *testing.T, rig *proctest.Rig, sender, attempt string) delivery.Delivery {
	t.Helper()
	body := large(t, twoEnvelopes(t, sender)).body
	sum := sha256.Sum256(body)
	d := delivery.Delivery{Route: delivery.GitHub, SenderID: sender, Attempt: attempt,
		Event: twoEnvelopesEvent, Received: time.Now(), Body: body,
		Digest: hex.EncodeToString(sum[:]), Size: int64(len(body))}
	d.Object = delivery.ObjectName(intaketest.Identity(t, d.Route, d.SenderID, d.Digest), d.Attempt)
	store, err := bodies.Open(rig.JS, bus.IntakeBodiesBucket)
	require.NoError(t, err)
	require.NoError(t, store.Put(t.Context(), d.Object, body))
	return d
}

func reclaimPass(t *testing.T, p *proctest.Processor, want int) {
	t.Helper()
	deleted, err := p.Reclaim(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, deleted)
}

func storeAttempt(t *testing.T, rig *proctest.Rig, d delivery.Delivery) {
	t.Helper()
	msg, err := d.Message()
	require.NoError(t, err)
	_, err = rig.JS.PublishMsg(msg)
	require.NoError(t, err)
}

func holdAttempt(t *testing.T, rig *proctest.Rig, d delivery.Delivery) {
	t.Helper()
	client, err := bus.Connect([]string{rig.URL}, bus.WithStreamMessageReads())
	require.NoError(t, err)
	t.Cleanup(client.Close)
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	require.NoError(t, err)
	store, err := held.Open(kv, clocktest.New(time.Now()))
	require.NoError(t, err)
	_, err = store.Hold(t.Context(), d, "refused")
	require.NoError(t, err)
}

func requireBody(t *testing.T, rig *proctest.Rig, d delivery.Delivery) {
	t.Helper()
	objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
	require.NoError(t, err)
	body, err := objects.GetBytes(d.Object, natsgo.Context(t.Context()))
	require.NoError(t, err)
	require.Equal(t, d.Body, body, "a referenced body must read back whole")
}

func TestAnObjectThatNoDeliveryNamesIsReclaimedAfterAnHour(t *testing.T) {
	t.Parallel()
	for _, heldLeader := range []bool{true, false} {
		name := "stale delivery leader"
		if heldLeader {
			name = "stale held leader"
		}
		// Not parallel: each row runs a three-server cluster of its own, and two
		// at once under GOMAXPROCS=2 starve each other's elections and creates.
		// The row runs to its end before the parallel rows below start.
		t.Run(name, func(t *testing.T) {
			staleReclaimLeader(t, heldLeader)
		})
	}

	t.Run("late held record", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		d := putOrphan(t, rig, "late held record", "first")
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, p, 0)
		clk.Advance(processor.ReclaimAge)
		reclaimPass(t, p, 1)
		holdAttempt(t, rig, d)
		_, err := p.TryHeld(t.Context())
		require.NoError(t, err)
		records, err := p.HeldRecords(t.Context())
		require.NoError(t, err)
		require.Empty(t, records)
		require.NotContains(t, rig.HeldKeys(t), held.Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest)))
		require.Equal(t, int64(1), intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.BodyAbsent}))
		lines := intaketest.LinesOf(t, rig.Logs, "intake held body absent")
		require.Len(t, lines, 1)
		require.Equal(t, "ERROR", lines[0]["level"])
		require.Equal(t, d.SenderID, lines[0]["delivery"])
	})

	t.Run("startup and once-a-minute passes", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		putOrphan(t, rig, "automatic reclaim", "first")
		proxy := proctest.StartWireProxy(t, rig.URL)
		var mu sync.Mutex
		listings := 0
		proxy.Set(func(msg *natsgo.Msg) bool {
			var request struct {
				LastBySubject string `json:"last_by_subj"`
			}
			if msg.Subject == "$JS.API.STREAM.MSG.GET.OBJ_"+bus.IntakeBodiesBucket && json.Unmarshal(msg.Data, &request) == nil && request.LastBySubject == "$O."+bus.IntakeBodiesBucket+".M.>" {
				mu.Lock()
				listings++
				mu.Unlock()
			}
			return true
		}, nil)
		p := rig.StartProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
		awaitPass := func(n int) {
			testwait.Until(t, fmt.Sprintf("the automatic reclaim's listing %d", n), func() (int, bool) {
				mu.Lock()
				defer mu.Unlock()
				return listings, listings >= n
			})
		}
		awaitPass(1)
		for n := 2; n <= 62; n++ {
			clk.AwaitArmedAt(t, "the next reclaim pass", clk.Now().Add(processor.ReclaimInterval))
			clk.Advance(processor.ReclaimInterval)
			awaitPass(n)
		}
		awaitObjects(t, rig, 0)
		p.Kill(t)
	})

	for _, row := range []struct {
		name    string
		stopped time.Duration
	}{
		{"put just after a pass of the reclaim", 0},
		{"processor stopped for part of the object's hour", 30 * time.Minute},
		{"processor stopped until 2 hours after the put", 2 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			clk := clocktest.New(time.Now())
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
			reclaimPass(t, p, 0)
			d := putOrphan(t, rig, "orphan", "first")
			if row.stopped > 0 {
				clk.Advance(row.stopped)
				p = rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
			} else {
				clk.Advance(time.Minute)
			}
			reclaimPass(t, p, 0)
			for range 59 {
				clk.Advance(time.Minute)
				reclaimPass(t, p, 0)
			}
			requireBody(t, rig, d)
			clk.Advance(time.Minute)
			reclaimPass(t, p, 1)
			require.Empty(t, objectSubjects(t, rig, bus.IntakeBodiesBucket))
		})
	}

	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		d := putOrphan(t, rig, "restart", "first")
		first := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, first, 0)
		clk.Advance(processor.ReclaimAge - time.Minute)
		second := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, second, 0)
		clk.Advance(processor.ReclaimAge - time.Nanosecond)
		reclaimPass(t, second, 0)
		requireBody(t, rig, d)
		clk.Advance(time.Nanosecond)
		reclaimPass(t, second, 1)
	})

	for _, kind := range []string{"backlog", "held"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			clk := clocktest.New(time.Now())
			d := putOrphan(t, rig, kind, "first")
			if kind == "backlog" {
				storeAttempt(t, rig, d)
			} else {
				holdAttempt(t, rig, d)
			}
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
			reclaimPass(t, p, 0)
			clk.Advance(2 * processor.ReclaimAge)
			reclaimPass(t, p, 0)
			requireBody(t, rig, d)
		})
	}

	t.Run("two copies", func(t *testing.T) {
		t.Parallel()
		window := 100 * time.Millisecond
		rig := stateRig(t, intaketest.DuplicateWindow(window))
		clk := clocktest.New(time.Now())
		first := putOrphan(t, rig, "same sender", "first")
		second := putOrphan(t, rig, "same sender", "second")
		third := putOrphan(t, rig, "same sender", "third")
		storeAttempt(t, rig, first)
		afterTheWindow(window) // The server's own duplicate window, not the reclaim's clock.
		storeAttempt(t, rig, second)
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, p, 0)
		clk.Advance(processor.ReclaimAge)
		reclaimPass(t, p, 1)
		requireBody(t, rig, first)
		requireBody(t, rig, second)
		require.NotContains(t, rig.Objects(t), third.Object)
	})

	for _, heldFirst := range []bool{false, true} {
		name := "a second attempt's object while the first attempt's delivery is stored: reclaimed"
		if heldFirst {
			name = "a second attempt's object while a held record names the first attempt: reclaimed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			clk := clocktest.New(time.Now())
			first := putOrphan(t, rig, "same sender", "stored")
			other := putOrphan(t, rig, "same sender", "orphan")
			if heldFirst {
				holdAttempt(t, rig, first)
			} else {
				storeAttempt(t, rig, first)
			}
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
			reclaimPass(t, p, 0)
			clk.Advance(processor.ReclaimAge)
			reclaimPass(t, p, 1)
			requireBody(t, rig, first)
			require.NotContains(t, rig.Objects(t), other.Object)
		})
	}

	t.Run("late delivery", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		d := putOrphan(t, rig, "late delivery", "first")
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, p, 0)
		clk.Advance(processor.ReclaimAge)
		reclaimPass(t, p, 1)
		storeAttempt(t, rig, d)
		running := rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitAcknowledged(t, rig)
		testwait.Until(t, "body_absent counted", func() (int64, bool) {
			n := intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.BodyAbsent})
			return n, n == 1
		})
		lines := intaketest.LinesOf(t, rig.Logs, "intake delivery body absent")
		require.Len(t, lines, 1)
		require.Equal(t, "ERROR", lines[0]["level"])
		require.Equal(t, d.SenderID, lines[0]["delivery"])
	})

	t.Run("fence key", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		putOrphan(t, rig, "fence key", "first")
		p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, p, 0)
		clk.Advance(processor.ReclaimAge)
		reclaimPass(t, p, 1)
		records, err := p.HeldRecords(t.Context())
		require.NoError(t, err)
		require.Empty(t, records)
		_, err = p.TryHeld(t.Context())
		require.NoError(t, err)
		require.Zero(t, intaketest.Count(p.Metrics, held.HeldMetric, nil))
	})

	t.Run("fences", func(t *testing.T) {
		for _, fence := range []string{"delivery", "held"} {
			faults := []string{"wrong last sequence", "no answer", "refusal"}
			if fence == "held" {
				faults = append(faults, "full store")
			}
			for _, fault := range faults {
				t.Run(fence+"/"+fault, func(t *testing.T) {
					t.Parallel()
					rig := stateRig(t)
					clk := clocktest.New(time.Now())
					d := putOrphan(t, rig, "fences", "first")
					proxy := proctest.StartWireProxy(t, rig.URL)
					p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
					reclaimPass(t, p, 0)
					clk.Advance(processor.ReclaimAge)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					subject := bus.IntakeDeliveryFenceSubject
					stream := bus.IntakeDeliveriesStream
					if fence == "held" {
						subject = "$KV." + bus.IntakeHeldBucket + "." + bus.IntakeHeldFenceKey
						stream = "KV_" + bus.IntakeHeldBucket
					}
					called := make(chan struct{}, 1)
					mutation := make(chan error, 1)
					proxy.Set(func(msg *natsgo.Msg) bool {
						if msg.Subject != subject {
							return true
						}
						called <- struct{}{}
						if fault == "no answer" {
							cancel()
							return false
						}
						var err error
						switch fault {
						case "wrong last sequence":
							if fence == "delivery" {
								m, e := d.Message()
								err = e
								if e == nil {
									_, err = rig.JS.PublishMsg(m)
								}
							} else {
								kv, e := rig.JS.KeyValue(bus.IntakeHeldBucket)
								err = e
								if e == nil {
									_, err = kv.Put(held.Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest)), []byte("a concurrent record"))
								}
							}
						case "refusal", "full store":
							var info *natsgo.StreamInfo
							info, err = rig.JS.StreamInfo(stream)
							if err == nil {
								config := info.Config
								if fault == "refusal" {
									config.MaxMsgSize = 1
								} else {
									config.MaxMsgs = int64(info.State.Msgs)
									if config.MaxMsgs == 0 {
										config.MaxMsgs = 1
									}
									kv, e := rig.JS.KeyValue(bus.IntakeHeldBucket)
									err = e
									if e == nil {
										_, err = kv.Put("fill", []byte("full"))
									}
								}
								if err == nil {
									_, err = rig.JS.UpdateStream(&config)
								}
							}
						}
						mutation <- err
						return true
					}, nil)
					deleted, err := p.Reclaim(ctx)
					require.Error(t, err)
					require.Zero(t, deleted)
					testwait.Receive(t, "the conditional "+fence+" fence", called)
					if fault != "no answer" {
						require.NoError(t, testwait.Receive(t, "the concurrent store change", mutation))
					}
					proxy.Set(nil, nil)
					requireBody(t, rig, d)
				})
			}
		}
		t.Run("both acknowledgements guard the exact subjects and last revisions", func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			clk := clocktest.New(time.Now())
			d := putOrphan(t, rig, "successful fences", "first")
			identity := intaketest.Identity(t, d.Route, d.SenderID, d.Digest)
			kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
			require.NoError(t, err)
			_, err = kv.Put(held.Key(identity), []byte("old"))
			require.NoError(t, err)
			require.NoError(t, kv.Delete(held.Key(identity)))
			marker, err := rig.JS.GetLastMsg("KV_"+bus.IntakeHeldBucket, "$KV."+bus.IntakeHeldBucket+"."+held.Key(identity))
			require.NoError(t, err)
			proxy := proctest.StartWireProxy(t, rig.URL)
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
			reclaimPass(t, p, 0)
			clk.Advance(processor.ReclaimAge)
			var mu sync.Mutex
			var fences []*natsgo.Msg
			proxy.Set(func(msg *natsgo.Msg) bool {
				if msg.Subject == bus.IntakeDeliveryFenceSubject || msg.Subject == "$KV."+bus.IntakeHeldBucket+"."+bus.IntakeHeldFenceKey {
					mu.Lock()
					fences = append(fences, msg)
					mu.Unlock()
				}
				return true
			}, nil)
			reclaimPass(t, p, 1)
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, fences, 2)
			require.Equal(t, bus.IntakeDeliveryFenceSubject, fences[0].Subject)
			require.Equal(t, "0", fences[0].Header.Get(natsgo.ExpectedLastSubjSeqHdr))
			require.Equal(t, delivery.Subject(identity, d.Attempt), fences[0].Header.Get("Nats-Expected-Last-Subject-Sequence-Subject"))
			require.Equal(t, "$KV."+bus.IntakeHeldBucket+"."+bus.IntakeHeldFenceKey, fences[1].Subject)
			require.Equal(t, fmt.Sprint(marker.Sequence), fences[1].Header.Get(natsgo.ExpectedLastSubjSeqHdr))
			require.Equal(t, marker.Subject, fences[1].Header.Get("Nats-Expected-Last-Subject-Sequence-Subject"))
			require.Zero(t, rig.Stored(t), "interest retention must discard the delivery fence")
		})
	})
	t.Run("body-token receipts", bodyTokenReclaimRows)
}

func TestTheReclaimReadsEachRecordFromTheLeader(t *testing.T) {
	t.Parallel()
	rig := stateRig(t)
	clk := clocktest.New(time.Now())
	d := putOrphan(t, rig, "read order", "first")
	storeAttempt(t, rig, d)
	proxy := proctest.StartWireProxy(t, rig.URL)
	p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: proxy.URL()})
	reclaimPass(t, p, 0)
	clk.Advance(processor.ReclaimAge)
	calls, err := rig.Conn.SubscribeSync("$JS.API.>")
	require.NoError(t, err)
	defer calls.Unsubscribe()
	require.NoError(t, rig.Conn.Flush())
	reached, release := make(chan struct{}), make(chan struct{})
	proxy.Set(func(msg *natsgo.Msg) bool {
		if msg.Subject == "$JS.API.STREAM.MSG.GET."+bus.IntakeDeliveriesStream || strings.HasPrefix(msg.Subject, "$JS.API.DIRECT.GET."+bus.IntakeDeliveriesStream) {
			close(reached)
			select {
			case <-release:
			case <-t.Context().Done():
			}
		}
		return true
	}, nil)
	type result struct {
		deleted int
		err     error
	}
	done := make(chan result, 1)
	go func() { n, err := p.Reclaim(t.Context()); done <- result{n, err} }()
	testwait.Receive(t, "the reclaim to reach its delivery read", reached)
	holdAttempt(t, rig, d)
	sub, err := rig.JS.PullSubscribe(delivery.Filter(d.Route), delivery.Durable(d.Route), natsgo.Bind(bus.IntakeDeliveriesStream, delivery.Durable(d.Route)))
	require.NoError(t, err)
	defer sub.Unsubscribe()
	msgs, err := sub.Fetch(1, natsgo.Context(t.Context()))
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.NoError(t, msgs[0].AckSync(natsgo.Context(t.Context())))
	testwait.Until(t, "the interest stream to drop the acknowledged delivery", func() (uint64, bool) {
		info, err := rig.JS.StreamInfo(bus.IntakeDeliveriesStream)
		require.NoError(t, err)
		return info.State.Msgs, info.State.Msgs == 0
	})
	close(release)
	got := testwait.Receive(t, "the reclaim after the delivery was held and acknowledged", done)
	require.NoError(t, got.err)
	require.Zero(t, got.deleted)
	require.NoError(t, rig.Conn.Flush())
	pending, _, err := calls.Pending()
	require.NoError(t, err)
	var reads []string
	for range pending {
		msg, err := calls.NextMsgWithContext(t.Context())
		require.NoError(t, err)
		require.NotContains(t, msg.Subject, "DIRECT.GET")
		require.False(t, strings.Contains(msg.Subject, "CONSUMER.CREATE."+bus.IntakeDeliveriesStream), "a consumer on the delivery stream")
		if msg.Subject == "$JS.API.STREAM.MSG.GET."+bus.IntakeDeliveriesStream || msg.Subject == "$JS.API.STREAM.MSG.GET.KV_"+bus.IntakeHeldBucket {
			var request struct {
				LastBySubject string `json:"last_by_subj"`
			}
			require.NoError(t, json.Unmarshal(msg.Data, &request))
			require.NotEmpty(t, request.LastBySubject, "a whole-stream scan instead of the attempt's message get")
			reads = append(reads, request.LastBySubject)
		}
	}
	identity := intaketest.Identity(t, d.Route, d.SenderID, d.Digest)
	require.Equal(t, []string{delivery.Subject(identity, d.Attempt), "$KV." + bus.IntakeHeldBucket + "." + held.Key(identity)}, reads)
}
