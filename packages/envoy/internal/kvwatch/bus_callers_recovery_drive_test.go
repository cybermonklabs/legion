package kvwatch_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A watcher's move to the recovered connection (Rewatch, a reconnect hook of the bus client) opens
// its bucket (bus.OpenKeyValue): a lookup of the bucket, then the open of its jetstream handle, each
// one STREAM.INFO of the bucket's stream. An open whose request the drop of the connection lost
// ends the hook's run at the drop, and the client runs its reconnect hooks again on the connection
// it reconnects (bus.Client's rewatch, while the hooks are due), so the watcher opens its bucket
// again there and follows it. A relay drops the run's request on its way to the server, so the
// request waits for a reply that never comes, and then drops the connection, which the client dials
// again through the relay. One row loses each of the open's two requests. The watcher's own probe
// timers never fire, so the only STREAM.INFO of the bucket after its first read is the open's.
func TestAWatcherOpenTheDropLostIsMadeAgainByTheNextRunOfTheReconnectHooks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// pass is how many of the open's requests the relay lets through before the one it drops.
		pass int
	}{
		{"openExisting's lookup (bus.namedRequests)", 0},
		{"openExisting's handle open (wrapKeyValue)", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const bucket = "kvwatch-reopen-lost"
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO.KV_"+bucket)
			client, err := bus.Connect([]string{relay.URL()}, bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			js, err := bus.JetStreamOn(client.Connection(), testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), js, &natsgo.KeyValueConfig{Bucket: bucket})
			if err != nil {
				t.Fatal(err)
			}
			into := newSeen()
			w := kvwatch.New("reopen loss", kv, into, kvwatch.WithAfterFunc((&pending{}).afterFunc()), answeredRewatch(t))
			t.Cleanup(w.Stop)
			w.Start()
			eventually(t, "the watcher's first complete read", w.Following)
			runs := make(chan error, 16)
			client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
				err := w.Rewatch(ctx, conn)
				runs <- err
				return err
			})

			relay.PassThenDrop(row.pass, 1)
			relay.Drop()
			testwait.Until(t, "the hook run's open to send the request the relay drops (the last read is how many it sent)", func() (int, bool) {
				sent := relay.Sent()
				return sent, sent > row.pass
			})
			relay.Drop()
			if err := testwait.Receive(t, "the end of the hook run whose open the drop lost", runs); err == nil {
				t.Fatal("the hook run whose open the drop lost moved the watcher, want its open to end at the drop")
			} else {
				t.Logf("the hook run whose open the drop lost ended: %v", err)
			}
			if err := testwait.Receive(t, "the next run of the reconnect hooks once the connection was back", runs); err != nil {
				t.Fatalf("the next run of the reconnect hooks once the connection was back = %v, want the watcher moved", err)
			}
			eventually(t, "the moved watcher's read to complete", w.Following)
			if _, err := w.KV().Put("after-the-move", []byte("1")); err != nil {
				t.Fatalf("a write through the moved handle: %v", err)
			}
			eventually(t, "the moved watcher to deliver a write made after the move", func() bool { return into.has("after-the-move") })
			if err := w.Err(); err != nil {
				t.Fatalf("the moved watcher ended: %v", err)
			}
		})
	}
}
