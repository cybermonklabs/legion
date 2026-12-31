package kvwatch_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAWatcherOpenTheDropLostIsMadeAgainByTheNextRunOfTheReconnectHooks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		pass int
	}{
		{"the lookup of the bucket", 0},
		{"the open of the bucket's handle", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const bucket = "kvwatch-reopen-lost"
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO.KV_"+bucket)
			client := bustest.HeldClient(t, relay.URL(), bus.WithReconnectWait(10*time.Millisecond))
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
			completed := len(into.completions())
			type hookRun struct {
				err   error
				begun int
			}
			runs := make(chan hookRun, 16)
			client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
				before := len(into.reads())
				err := w.Rewatch(ctx, conn)
				runs <- hookRun{err: err, begun: len(into.reads()) - before}
				return err
			})

			relay.PassThenDrop(row.pass, 1)
			relay.Drop()
			testwait.Until(t, "the hook run's open to send the request the relay drops (the last read is how many it sent)", func() (int, bool) {
				sent := relay.Sent()
				return sent, sent > row.pass
			})
			relay.Drop()
			lost := testwait.Receive(t, "the end of the hook run whose open the drop lost", runs)
			if lost.err == nil || !strings.HasPrefix(lost.err.Error(), "open reopen loss KV bucket: ") ||
				!errors.Is(lost.err, bus.ErrRequestLostWithConnection) && !errors.Is(lost.err, context.Canceled) {
				t.Fatalf("the hook run whose open the drop lost ended with %v, want the open's failure: the drop's loss, or the end of the run the drop ended", lost.err)
			}
			next := testwait.Receive(t, "the next run of the reconnect hooks once the connection was back", runs)
			if next.err != nil || next.begun == 0 {
				t.Fatalf("the next run of the reconnect hooks once the connection was back = %v and began %d reads of the bucket, want the watcher moved and reading the bucket again", next.err, next.begun)
			}
			testwait.Until(t, "the read the moved watcher began to complete", func() (int, bool) {
				done := len(into.completions())
				return done, done > completed && w.Following()
			})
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
