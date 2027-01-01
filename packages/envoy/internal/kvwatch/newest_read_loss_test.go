package kvwatch_test

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAReadWhoseNewestRecordReadLostItsConnectionIsReadAgainByItsWatcher(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		options []kvwatch.Option
		wait    time.Duration
	}{
		{name: "rereadDelay", wait: readAgainAfter},
		{name: "WithRereadBackoff", options: []kvwatch.Option{kvwatch.WithRereadBackoff(backoff)}, wait: backoff.Wait(0)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			client := bustest.HeldClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
			js, err := client.Connection().JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			kv, err := bus.EnsureKeyValue(t.Context(), client.Connection(), js, &natsgo.KeyValueConfig{Bucket: testBucketName})
			if err != nil {
				t.Fatalf("bucket: %v", err)
			}
			putKeys(t, kv, "a.one", "b.unwatched")
			into := newSeen()
			into.hold("a.gone")
			timers := &pending{}
			logger, records := jsonLogger(t)
			w := kvwatch.New("test cache", kv, into, append([]kvwatch.Option{kvwatch.WithKeys("a.*"), kvwatchtest.WithoutStreamProbe(), kvwatch.WithLogger(logger),
				kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc())}, row.options...)...)
			t.Cleanup(w.Stop)

			held := hold.Hold("$JS.API.STREAM.MSG.GET.KV_" + testBucketName)
			w.Start()
			testwait.Receive(t, "the hold to withhold the reply of the read of the newest record of the watcher's keys", held.Withheld())
			hold.Cut()
			eventually(t, "the watcher's read to end once its leader read lost its reply", w.Ready)
			connected := client.Connection().IsConnected()
			hold.Restore()

			lines := matching(records(), "WARN", newestUnread)
			if len(lines) != 1 || lines[0]["bucket"] != testBucketName {
				t.Fatalf("the lost leader read was logged %v; want one WARN naming bucket %s", lines, testBucketName)
			}
			if cause, _ := lines[0]["error"].(string); !strings.Contains(cause, bus.ErrRequestLostWithConnection.Error()) {
				t.Fatalf("the lost leader read's WARN names %q; want the loss, %q", cause, bus.ErrRequestLostWithConnection)
			}
			if connected {
				t.Fatal("the read ended only once its connection was back; want it ended while the connection was down")
			}
			if w.Following() || !into.has("a.gone") || len(into.completions()) != 0 {
				t.Fatalf("after the lost leader read: Following %v, gone row kept %v, %d reads completed; want not following, the row kept, none completed",
					w.Following(), into.has("a.gone"), len(into.completions()))
			}
			if armed := timers.armed(row.wait); len(armed) != 1 {
				t.Fatalf("the watcher armed %d re-reads of %v after the lost leader read; want one", len(armed), row.wait)
			}

			testwait.Until(t, "the watcher's client to reconnect", func() (string, bool) {
				return client.Connection().Status().String(), client.Connection().IsConnected()
			})
			timers.last(t, row.wait).fire()
			eventually(t, "the re-read's completion", w.Following)
			if into.has("a.gone") || !into.has("a.one") {
				t.Fatalf("after the re-read: gone row %v, bucket's row %v; want the gone row swept, the bucket's kept", into.has("a.gone"), into.has("a.one"))
			}
		})
	}
}
