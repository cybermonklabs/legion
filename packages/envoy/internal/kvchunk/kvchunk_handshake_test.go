package kvchunk_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const heldBound = 300 * time.Millisecond

func TestAChunkedWriteBegunDuringAHeldHandshakeAnswersAtItsBoundAndWritesNothing(t *testing.T) {
	_, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\njetstream {}\n", kvchunktest.MaxPayload), []string{"-js"}, true)
	hold := testnats.StartHandshakeHold(t, uri)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithPromptReconnect())
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	conn := client.Connection()
	if got := conn.MaxPayload(); got != kvchunktest.MaxPayload {
		t.Fatalf("the server's max payload is %d bytes, want %d", got, kvchunktest.MaxPayload)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const bucket = "kvchunk_held"
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	legacy, err := js.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket's legacy handle: %v", err)
	}
	record := []byte(`{"topics":["` + strings.Repeat("x", 3*kvchunktest.MaxPayload) + `"]}`)
	var heads atomic.Int64
	write := func(ctx context.Context, key string) (kvchunk.Written, error) {
		return kvchunk.Write(ctx, kv, key, record, nil, kvchunk.Layout{}, func(_ context.Context, kv bus.KeyValue, head []byte) (uint64, error) {
			heads.Add(1)
			return kv.Put(key, head)
		}, time.Now, slog.Default(), "record", nil)
	}
	stores := func(t *testing.T, key, when string, want []string) []string {
		t.Helper()
		ctx := testwait.Context(t)
		called := heads.Load()
		written, err := write(ctx, key)
		if err != nil || !written.Stored || !written.Layout.Chunked() || heads.Load()-called != 1 {
			t.Fatalf("control: a write of %s %s: %+v (%v), head called %d time(s); want a chunked record stored and its head called once",
				key, when, written, err, heads.Load()-called)
		}
		want = slices.Sorted(slices.Values(append(slices.Clone(want), written.Layout.Keys()...)))
		if live := kvchunktest.LiveChunkKeys(t, legacy); !slices.Equal(live, want) {
			t.Fatalf("control: after a write of %s %s the bucket holds the chunks %v, want %v", key, when, live, want)
		}
		return want
	}
	before := stores(t, "before", "before the hold", nil)

	if connectTimeout := conn.Opts.Timeout; heldBound >= connectTimeout {
		t.Fatalf("the row's bound, %s, is not below the client's connect timeout, %s: a write would wait out the attempt that holds it", heldBound, connectTimeout)
	}
	hold.HoldReconnectUntilEnded(t, conn)
	called := heads.Load()
	answers := hold.AnswersWithinAttempt(t, conn, "a chunked write during the held handshake", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		written, err := write(ctx, "held")
		if written != (kvchunk.Written{}) {
			return fmt.Errorf("a write that answered %+v, with %v", written, err)
		}
		if ctx.Err() == nil {
			return fmt.Errorf("%w, with its ctx not yet ended: it did not wait for the connection within its bound", err)
		}
		return err
	})
	const want = "write the record held: read the server's max payload: bus: NATS is reconnecting: context deadline exceeded"
	if err := answers[0]; !errors.Is(err, bus.ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) || err.Error() != want {
		t.Fatalf("a chunked write during the held handshake answered %v, want %q", err, want)
	}
	if n := heads.Load() - called; n != 0 {
		t.Fatalf("the head of the write made during the held handshake was called %d time(s), want none", n)
	}

	hold.Release()
	testwait.Until(t, "the connection to reconnect once the hold was released", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})
	if live := kvchunktest.LiveChunkKeys(t, legacy); !slices.Equal(live, before) {
		t.Fatalf("once the hold was released the bucket holds the chunks %v, want only %v, the write's before the hold: the write made during the hold sent a chunk", live, before)
	}
	if _, err := kv.Get("held"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("once the hold was released a read of the key written during the hold answered %v, want nats.ErrKeyNotFound", err)
	}
	stores(t, "held", "once the hold was released", before)
}
