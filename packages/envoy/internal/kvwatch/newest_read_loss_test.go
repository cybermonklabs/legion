package kvwatch_test

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read whose read of the newest record of its keys from the stream's leader
// (bus.KeyValue.LastRevisionFromLeader) loses its reply with its connection is read again by its
// own watcher (completeRead, readAgainLater): the lost read is logged at WARN naming the loss, the
// read completes nothing, so the copy keeps a row the bucket does not hold, and the watcher arms
// its re-read, after rereadDelay or, for a watcher given a re-read backoff, after that backoff's
// first wait (armReread). Once the connection is back that re-read completes and sweeps the row.
//
// The watcher's bucket handle is on a client through a hold that withholds the leader read's reply
// and then cuts the connection, refusing every reconnect until the read has ended. The watcher
// watches some keys and a key it does not watch is the stream's last, so its stream read after the
// scan finds a record past what it applied and the read reads its newest record from the leader.
// The watcher's waits are the test's to fire (pending), and the client's own bounds are held to the
// give-up (bustest.HeldClient), so no bound ends the leader read before the loss does.
//
// The control is completeRead with the re-read taken out of its failed leader read: the read ends
// with no re-read armed, and nothing reads the bucket again.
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
			w := kvwatch.New("test cache", kv, into, append([]kvwatch.Option{kvwatch.WithKeys("a.*"), kvwatch.WithStreamProbeInterval(0), kvwatch.WithLogger(logger),
				kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc())}, row.options...)...)
			t.Cleanup(w.Stop)

			held := hold.Hold("$JS.API.STREAM.MSG.GET.KV_" + testBucketName)
			w.Start()
			testwait.Receive(t, "the hold to withhold the reply of the read of the newest record of the watcher's keys", held.Withheld())
			hold.Cut()
			// The read releases readiness once it has ended, whether it completed, armed its
			// re-read or did neither.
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
