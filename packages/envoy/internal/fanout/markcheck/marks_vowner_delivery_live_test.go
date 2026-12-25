//go:build natslive

package markcheck

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func ownerPrivateDeliveries(t *testing.T, r *Rig, l *Listener) {
	t.Helper()
	ctx := testnats.Context(t)
	js := r.Ops.JetStream(bus.Stream)
	other, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable: "owner-private-control", AckPolicy: jetstream.AckExplicitPolicy,
		DeliverPolicy: jetstream.DeliverNewPolicy, FilterSubjects: markFamilies, Replicas: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	stored := uint64(0)
	for pathIndex, path := range []string{"ordinary", "prefetched", "restored"} {
		sid := "ses_private_" + path
		own := contracts.AgentSubject(Project, sid)
		client := r.Rig.ConnectSession(t, 0, sid)
		var mu sync.Mutex
		var frames []listenertest.Frame
		var withheldReplies []listenertest.Frame
		var holdReplies atomic.Bool
		standIn := listenertest.StartStandIn(t, client, sid, func(frame listenertest.Frame) []string {
			mu.Lock()
			frames = append(frames, frame)
			held := holdReplies.Load()
			if held {
				withheldReplies = append(withheldReplies, frame)
			}
			mu.Unlock()
			if held {
				return nil
			}
			return []string{bus.RelayReplyReceived, bus.RelayReplyDone}
		})
		registerOnListener(t, l, sid, "private-epoch", own)
		settle := func() uint64 {
			seq := ownerStoreEnvelope(t, r, own, 0)
			requireOnlyFrame(t, path+": the later ordinary message", standIn, seq)
			within(t, path+": no ack pending and the ack floor past the later ordinary message", settleWithin, func() (string, bool) {
				info := ownerConsumerInfo(t, r, sid)
				return fmt.Sprintf("ack pending %d, floor %d, want at least %d", info.NumAckPending, info.AckFloor.Stream, seq),
					info.NumAckPending == 0 && info.AckFloor.Stream >= seq
			})
			return seq
		}
		settle()
		for _, oversized := range []bool{false, true} {
			for familyIndex, subject := range []string{
				native.OwnerWakePrefix + nativeaccounts.RigOwner,
				native.MarkOwnerPrefix + nativeaccounts.RigOwner + "." + sid,
			} {
				func() {
					releaseReplies := sync.OnceFunc(func() {
						mu.Lock()
						holdReplies.Store(false)
						waiting := withheldReplies
						withheldReplies = nil
						mu.Unlock()
						for _, frame := range waiting {
							standIn.Reply(frame, bus.RelayReplyReceived)
							standIn.Reply(frame, bus.RelayReplyDone)
						}
					})
					defer releaseReplies()
					settle()
					ownerWidenFilter(t, r, sid)
					before := ownerListenerSeries(t, l, "envoy_listener_mark_family_withheld_total")
					if path == "prefetched" {
						holdReplies.Store(true)
						seq := ownerStoreEnvelope(t, r, own, 0)
						frame := standIn.Next(t)
						if frameSeq(t, frame) != seq {
							t.Fatalf("the prefetched path's held frame is not the public message at %d", seq)
						}
					}
					var dropped *testnats.RecordedPublishes
					var releaseHold func()
					var hold listenertest.Hold
					var after uint64
					if path == "restored" {
						name, _ := bus.SessionConsumerName(sid)
						dropped = l.Proxy.DropPublishes("$JS.ACK." + bus.Stream + "." + name + ".")
						defer dropped.Release()
						after = l.Control.Seq(t)
						hold = l.Control.Arm(t, listenertest.BarrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: sid})
						releaseHold = sync.OnceFunc(func() { l.Control.Release(t, hold.ID) })
						defer releaseHold()
					}
					size := 0
					if oversized {
						size = int(r.Ops.Conn(bus.Stream).MaxPayload()) - 16
					}
					seq := ownerStoreEnvelope(t, r, subject, size)
					stored++
					if path == "restored" {
						reached := l.Control.AwaitReached(t, after, hold)
						if reached.Boundary == nil || reached.Boundary.StartSeq > seq {
							t.Fatalf("the restart begins past the private message at %d: %+v", seq, reached.Boundary)
						}
						if len(dropped.Publishes()) != 1 {
							t.Fatalf("the lost private acknowledgement was published %d times, want once", len(dropped.Publishes()))
						}
						dropped.Release()
						ownerWidenFilter(t, r, sid)
						releaseHold()
					}
					want := before + 1
					if path == "restored" {
						want++
					}
					within(t, fmt.Sprintf("%s size %d family %d: private delivery withheld", path, size, familyIndex), settleWithin, func() (float64, bool) {
						func() {
							mu.Lock()
							defer mu.Unlock()
							for _, frame := range frames {
								if frameSeq(t, frame) == seq {
									t.Fatalf("%s: the session received a payload or notice of the private message at %d", path, seq)
								}
							}
						}()
						count := ownerListenerSeries(t, l, "envoy_listener_mark_family_withheld_total")
						return count, count == want
					})
					if path == "prefetched" {
						releaseReplies()
					}
					later := settle()
					if later <= seq {
						t.Fatalf("the ordinary message at %d is not after the withheld private message at %d", later, seq)
					}
					msg, err := r.Ops.Leader(bus.Stream).MessageAt(ctx, bus.Stream, seq)
					if err != nil || msg.Subject != subject {
						t.Fatalf("withholding changed the stream message at %d: %v", seq, err)
					}
					for line := range strings.Lines(l.Output.Lines("session relay record")) {
						var record struct {
							SessionID string   `json:"session_id"`
							Seqs      []uint64 `json:"stream_seqs"`
						}
						if json.Unmarshal([]byte(line), &record) == nil && record.SessionID == sid && slices.Contains(record.Seqs, seq) {
							t.Fatalf("%s: the private message left a recorded outstanding frame: %s", path, line)
						}
					}
					t.Logf("private path %d %s, oversized %t, family %d: withheld %d; ordinary %d settled", pathIndex, path, oversized, familyIndex, seq, later)
				}()
			}
		}
	}
	info, err := other.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.NumPending != stored || info.NumAckPending != 0 || info.AckFloor.Stream != 0 {
		t.Fatalf("the other consumer changed: pending %d, ack pending %d, floor %d; want %d, 0, 0",
			info.NumPending, info.NumAckPending, info.AckFloor.Stream, stored)
	}
}

func ownerConsumerInfo(t *testing.T, r *Rig, sid string) *jetstream.ConsumerInfo {
	t.Helper()
	name, ok := bus.SessionConsumerName(sid)
	if !ok {
		t.Fatalf("no consumer name for %s", sid)
	}
	return within(t, "the session consumer "+name+" to exist", settleWithin, func() (*jetstream.ConsumerInfo, bool) {
		consumer, err := r.Ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, name)
		if err != nil {
			return nil, false
		}
		return consumer.CachedInfo(), true
	})
}

func ownerWidenFilter(t *testing.T, r *Rig, sid string) {
	t.Helper()
	config := ownerConsumerInfo(t, r, sid).Config
	config.FilterSubject = ""
	config.FilterSubjects = append([]string{contracts.AgentSubject(Project, sid)}, markFamilies...)
	if _, err := r.Ops.JetStream(bus.Stream).UpdateConsumer(testnats.Context(t), bus.Stream, config); err != nil {
		t.Fatalf("write the older listener's consumer filter: %v", err)
	}
}

func ownerStoreEnvelope(t *testing.T, r *Rig, subject string, size int) uint64 {
	t.Helper()
	key := fmt.Sprintf("private-%d", time.Now().UnixNano())
	item := contracts.Envelope{EventID: key, Source: "agent", SourceEventID: key, Topic: subject,
		DedupeKey: key, IssuedAt: time.Now().UnixMilli(), PayloadSummary: "owner-family check", TraceID: key}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if size > 0 {
		item.Payload = strings.Repeat("p", size-len(data)-len(`"payload":"",`))
		data, err = json.Marshal(item)
		if err != nil || len(data) != size {
			t.Fatalf("the oversized source is %d bytes, want %d: %v", len(data), size, err)
		}
	}
	ack, err := r.Ops.JetStream(bus.Stream).Publish(testnats.Context(t), subject, data)
	if err != nil {
		t.Fatalf("store the %d-byte source on %s: %v", len(data), subject, err)
	}
	return ack.Sequence
}
