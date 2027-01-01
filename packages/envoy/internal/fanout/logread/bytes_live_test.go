//go:build natslive

package logread

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestLiveEightReadersBoundOutstandingBytes(t *testing.T) {
	const messages = 192
	const readersCount = 8
	const payloadBytes = 64 << 10
	const pendingBytes = 64 << 20
	srv, _ := testnats.StartOptions(t, &natsserver.Options{
		Host: "127.0.0.1", Port: -1, JetStream: true,
		StoreDir: t.TempDir(), MaxPending: pendingBytes, WriteDeadline: 10 * time.Second,
	})
	admin := testnats.Connect(t, srv.ClientURL())
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	cfg := requiredSettings()
	cfg.Name, cfg.Subjects, cfg.Storage = "LOG", []string{"notifications.>"}, jetstream.FileStorage
	cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: "byte-limited-log"}
	stream, err := js.CreateStream(testwait.Context(t), cfg)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("x"), payloadBytes)
	for range messages {
		if _, err := js.PublishMsg(testwait.Context(t), &nats.Msg{Subject: "notifications.bytes", Data: payload}); err != nil {
			t.Fatal(err)
		}
	}
	info, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Bytes*readersCount <= pendingBytes {
		t.Fatalf("reader windows do not exceed pending limit: %d bytes", info.State.Bytes*readersCount)
	}
	proxy := testnats.StartProxy(t, srv.ClientURL())
	var disconnects atomic.Uint64
	conn := testnats.Connect(t, proxy.URL(), nats.NoReconnect(), nats.DisconnectErrHandler(func(*nats.Conn, error) { disconnects.Add(1) }))
	t.Cleanup(conn.Close)
	shared, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	rig := liveRig{js: shared, conn: conn, stream: stream}
	readers := make([]*Reader, readersCount)
	for i := range readers {
		readers[i] = openReader(t, rig, 1)
	}
	requests, err := admin.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT.LOG.>")
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Unsubscribe()
	if err := admin.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	finished := make(chan error, readersCount)
	ctx := testwait.Context(t)
	for i, r := range readers {
		go func() {
			for seq := uint64(1); seq <= messages; seq++ {
				m, err := r.Next(ctx)
				if err != nil {
					finished <- fmt.Errorf("reader %d at %d: %w", i, seq, err)
					return
				}
				if m.Seq != seq || !bytes.Equal(m.Data, payload) {
					finished <- fmt.Errorf("reader %d at %d received %d with %d bytes", i, seq, m.Seq, len(m.Data))
					return
				}
			}
			finished <- nil
		}()
	}
	seen := make(map[string]bool, readersCount)
	var outstandingBytes int
	for range readersCount {
		request, err := requests.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var pull struct {
			Batch    int `json:"batch"`
			MaxBytes int `json:"max_bytes"`
		}
		if err := json.Unmarshal(request.Data, &pull); err != nil {
			t.Fatal(err)
		}
		if pull.Batch < 1 || pull.Batch > 1000 || pull.MaxBytes < 1 || pull.MaxBytes > 4<<20 {
			t.Fatalf("shared reader pull exceeds its message/byte caps: batch=%d max_bytes=%d, want 1..1000 and 1..4194304", pull.Batch, pull.MaxBytes)
		}
		if seen[request.Subject] {
			t.Fatalf("reader issued a second pull before its first completed: %s", request.Subject)
		}
		seen[request.Subject] = true
		outstandingBytes += pull.MaxBytes
	}
	if outstandingBytes > pendingBytes/2 {
		t.Fatalf("eight reader pulls leave less than half the shared pending budget: bytes=%d limit=%d", outstandingBytes, pendingBytes)
	}
	for _, r := range readers {
		testwait.Until(t, "the reader's first request to finish while replies are blocked", func() (uint64, bool) {
			if slow := srv.NumSlowConsumers(); slow != 0 {
				t.Fatalf("shared log connection became a slow consumer: %d", slow)
			}
			consumer, err := js.Consumer(ctx, "LOG", r.consumer)
			if err != nil {
				t.Fatal(err)
			}
			state := consumer.CachedInfo()
			return state.Delivered.Stream, state.Delivered.Stream > 0 && (state.NumWaiting == 0 || state.Delivered.Stream == messages)
		})
	}
	if slow := srv.NumSlowConsumers(); slow != 0 {
		t.Fatalf("shared log connection became a slow consumer: %d", slow)
	}
	proxy.Restore()
	for range readers {
		if err := testwait.Receive(t, "each reader to reach the log end", finished); err != nil {
			t.Fatal(err)
		}
	}
	if slow, disconnected := srv.NumSlowConsumers(), disconnects.Load(); slow != 0 || disconnected != 0 {
		t.Fatalf("shared connection lost: slow=%d disconnects=%d", slow, disconnected)
	}
}
