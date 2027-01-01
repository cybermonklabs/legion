//go:build natslive

package logread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type liveRig struct {
	js      jetstream.JetStream
	conn    *nats.Conn
	stream  jetstream.Stream
	cluster *testnats.Cluster
}

func newLiveRig(t testing.TB) liveRig {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	cfg := requiredSettings()
	cfg.Name, cfg.Subjects, cfg.Replicas = "LOG", []string{"notifications.>"}, 3
	cfg.Storage, cfg.AllowDirect = jetstream.FileStorage, true
	cfg.DenyDelete = false
	cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: "log-identity"}
	stream, err := js.CreateStream(testwait.Context(t), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return liveRig{js: js, conn: conn, stream: stream, cluster: cluster}
}

func (rig liveRig) deleteThenPublish(t testing.TB, last uint64, deleted ...uint64) {
	t.Helper()
	for _, seq := range deleted {
		if err := rig.stream.DeleteMsg(testwait.Context(t), seq); err != nil {
			t.Fatal(err)
		}
	}
	rig.publish(t, 1)
	rig.cluster.AwaitStreamStored(t, "$G", "LOG", 3, last)
}

func (rig liveRig) publish(t testing.TB, count int) {
	t.Helper()
	ctx := testwait.Context(t)
	for i := range count {
		_, err := rig.js.PublishMsg(ctx, &nats.Msg{Subject: "notifications.test", Header: nats.Header{"Test-Header": {"kept"}, "Envoy-Log-Time": {"1"}}, Data: []byte(fmt.Sprintf("message-%d", i+1))})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func openReader(t testing.TB, rig liveRig, from uint64, opts ...Option) *Reader {
	t.Helper()
	r, err := Open(testwait.Context(t), rig.js, "LOG", from, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

// requireConsumerGone asks again each second, because no server answers a question that comes after the
// consumer's leader has deleted it and before the cluster's leader has.
func requireConsumerGone(t *testing.T, js jetstream.JetStream, name string) {
	t.Helper()
	testwait.Eventually(t, "the answer that the consumer "+name+" is gone", func() bool {
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
		defer cancel()
		_, err := js.Consumer(ctx, "LOG", name)
		return errors.Is(err, jetstream.ErrConsumerNotFound)
	})
}

func TestLiveReaderStartsAtNumberAndUsesStoredTime(t *testing.T) {
	rig := newLiveRig(t)
	rig.publish(t, 5)
	r := openReader(t, rig, 3)
	other := openReader(t, rig, 3)
	if r.consumer == other.consumer {
		t.Fatal("two readers share a consumer")
	}
	info, err := rig.js.Consumer(testwait.Context(t), "LOG", r.consumer)
	if err != nil {
		t.Fatal(err)
	}
	cfg := info.CachedInfo().Config
	if cfg.Durable != "" || cfg.AckPolicy != jetstream.AckNonePolicy || cfg.HeadersOnly || cfg.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || cfg.OptStartSeq != 3 {
		t.Fatalf("reader consumer: %+v", cfg)
	}
	for seq := uint64(3); seq <= 5; seq++ {
		got, err := r.Next(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := rig.stream.GetMsg(testwait.Context(t), seq)
		if err != nil {
			t.Fatal(err)
		}
		if got.Seq != seq || got.LogID != "log-identity" || got.StoredAt != raw.Time.UnixNano() || got.Header["Test-Header"][0] != "kept" || string(got.Data) != fmt.Sprintf("message-%d", seq) {
			t.Fatalf("sequence %d: %+v, stored at %v", seq, got, raw.Time)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	requireConsumerGone(t, rig.js, r.consumer)
	if _, err := r.Next(testwait.Context(t)); !errors.Is(err, ErrClosed) {
		t.Fatalf("Next after Close: %v", err)
	}
}

func TestLiveReaderReportsHole(t *testing.T) {
	rig := newLiveRig(t)
	rig.publish(t, 4)
	rig.deleteThenPublish(t, 5, 2, 3)
	r := openReader(t, rig, 1)
	if got, err := r.Next(testwait.Context(t)); err != nil || got.Seq != 1 {
		t.Fatalf("first message: %+v %v", got, err)
	}
	for range 2 {
		_, err := r.Next(testwait.Context(t))
		var hole *Hole
		if !errors.As(err, &hole) || hole.First != 2 || hole.Last != 3 {
			t.Fatalf("hole: %+v %v", hole, err)
		}
	}
}

func TestLiveReaderCountsInjectedForeignDelivery(t *testing.T) {
	rig := newLiveRig(t)
	rig.publish(t, 1)
	foreign, err := rig.js.CreateConsumer(testwait.Context(t), "LOG", jetstream.ConsumerConfig{
		AckPolicy: jetstream.AckNonePolicy, DeliverPolicy: jetstream.DeliverAllPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := openReader(t, rig, 2, WithWindow(2))
	requests, err := rig.conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT.LOG.>")
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Unsubscribe()
	if err := rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	type result struct {
		seq uint64
		err error
	}
	answered := make(chan result, 1)
	go func() { got, err := r.Next(testwait.Context(t)); answered <- result{got.Seq, err} }()
	request, err := requests.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.LOG."+foreign.CachedInfo().Name, request.Reply, []byte(`{"batch":1,"no_wait":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the injected delivery to be counted", func() bool { return r.Dropped() == 1 })
	rig.publish(t, 1)
	got := testwait.Receive(t, "the real delivery", answered)
	if got.err != nil || got.seq != 2 || r.Dropped() != 1 {
		t.Fatalf("real delivery: %+v dropped=%d", got, r.Dropped())
	}
}

func TestLiveReaderBoundsLookAheadAndResumesAfterConsumerDeletion(t *testing.T) {
	rig := newLiveRig(t)
	rig.publish(t, 12)
	r := openReader(t, rig, 1, WithWindow(4))
	got, err := r.Next(testwait.Context(t))
	if err != nil || got.Seq != 1 {
		t.Fatalf("first message: %+v %v", got, err)
	}
	consumer, err := rig.js.Consumer(testwait.Context(t), "LOG", r.consumer)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the bounded fetch to finish", func() (uint64, bool) {
		info, err := consumer.Info(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if info.Delivered.Stream > 4 {
			t.Fatalf("reader exceeded its window: delivered %d", info.Delivered.Stream)
		}
		return info.Delivered.Stream, info.Delivered.Stream == 4
	})
	old := r.consumer
	if err := rig.js.DeleteConsumer(testwait.Context(t), "LOG", old); err != nil {
		t.Fatal(err)
	}
	for seq := uint64(2); seq <= 12; seq++ {
		got, err := r.Next(testwait.Context(t))
		if err != nil || got.Seq != seq {
			t.Fatalf("after deletion at %d: %+v %v", seq, got, err)
		}
	}
	if r.consumer == old {
		t.Fatal("deleted consumer was not replaced")
	}
}

func TestLiveReaderLeaderReadsNeverUseDirectGet(t *testing.T) {
	rig := newLiveRig(t)
	rig.publish(t, 2)
	r := openReader(t, rig, 1)
	requests, err := rig.conn.SubscribeSync("$JS.API.>")
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Unsubscribe()
	if err := rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	info, err := r.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.LogID != "log-identity" || info.First != 1 || info.Last != 2 || !info.Config.AllowDirect || info.At.IsZero() {
		t.Fatalf("leader info: %+v", info)
	}
	got, err := r.Get(testwait.Context(t), 2)
	if err != nil || got.Seq != 2 || got.LogID != "log-identity" || got.StoredAt <= 1 {
		t.Fatalf("leader get: %+v %v", got, err)
	}
	seen := map[string]bool{}
	for range 2 {
		request, err := requests.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		seen[request.Subject] = true
	}
	if !seen["$JS.API.STREAM.INFO.LOG"] || !seen["$JS.API.STREAM.MSG.GET.LOG"] {
		t.Fatalf("leader read requests: %v", seen)
	}
	if _, err := r.Get(testwait.Context(t), 99); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("missing leader message: %v", err)
	}
}

func TestLiveCheckSettingsAgainstBusStream(t *testing.T) {
	data, err := json.Marshal(bus.StreamConfig())
	if err != nil {
		t.Fatal(err)
	}
	var cfg jetstream.StreamConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if err := CheckSettings(cfg); err == nil || !strings.Contains(err.Error(), "deny_delete") {
		t.Fatalf("current bus log settings: %v", err)
	}
}

func TestLiveReaderValidatesWindowAndStart(t *testing.T) {
	for _, from := range []uint64{0} {
		if _, err := Open(context.Background(), nil, "LOG", from); err == nil {
			t.Fatal("zero start accepted")
		}
	}
	for _, window := range []int{0, -1, 10001} {
		if _, err := Open(context.Background(), nil, "LOG", 1, WithWindow(window)); err == nil {
			t.Fatalf("window %d accepted", window)
		}
	}
}

func BenchmarkLiveReaders(b *testing.B) {
	rig := newLiveRig(b)
	ctx := context.Background()
	payload := make([]byte, 1024)
	for i := range 4000 {
		subject := "notifications.pace"
		if i%10 == 0 {
			subject = "notifications.envoy.notice.project.session"
		}
		if _, err := rig.js.PublishMsgAsync(&nats.Msg{Subject: subject, Data: payload}); err != nil {
			b.Fatal(err)
		}
	}
	select {
	case <-rig.js.PublishAsyncComplete():
	case <-time.After(time.Minute):
		b.Fatal("publishing benchmark input timed out")
	}
	for _, count := range []int{1, 8} {
		b.Run(fmt.Sprintf("readers_%d", count), func(b *testing.B) {
			if b.N > 4000 {
				b.Fatal("run with -benchtime=4000x or fewer iterations")
			}
			readers := make([]*Reader, count)
			for i := range count {
				readers[i] = openReader(b, rig, 1)
			}
			b.ResetTimer()
			var wg sync.WaitGroup
			for _, r := range readers {
				wg.Add(1)
				go func(r *Reader) {
					defer wg.Done()
					for seq := uint64(1); seq <= uint64(b.N); seq++ {
						got, err := r.Next(ctx)
						if err != nil || got.Seq != seq {
							b.Errorf("read %d: %+v %v", seq, got, err)
							return
						}
					}
				}(r)
			}
			wg.Wait()
			b.StopTimer()
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "msg/s/reader")
		})
	}
}
