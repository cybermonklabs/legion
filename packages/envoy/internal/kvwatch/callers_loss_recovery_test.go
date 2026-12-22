package kvwatch_test

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A failed stream read leaves no confirmation waiter behind. The next probe or read
// succeeds after reconnect; a scan whose stream read lost its reply fails with the loss, and one
// whose stop lost its reply keeps its complete result.
func TestEveryWatcherCallLostWithItsConnectionAnswersWithoutWaitingForReconnect(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Check", "WaitCaughtUp", "confirmStream", "watch", "drainScan's stream read", "drainScan"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			js, err := bus.JetStreamOn(client.Connection(), testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), js, &natsgo.KeyValueConfig{Bucket: "kvwatch-test"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kv.Put("kept", []byte("value")); err != nil {
				t.Fatal(err)
			}
			timers, logs := &pending{}, &logtest.Buffer{}
			into := newSeen()
			w := kvwatch.New("caller loss", kv, into, kvwatch.WithAfterFunc(timers.afterFunc()))
			t.Cleanup(w.Stop)
			w.Start()
			testwait.Until(t, "the watcher's first complete read", func() (bool, bool) { return w.Following(), w.Following() })
			ctx := testwait.Context(t)
			prefix := "$JS.API.STREAM.INFO.KV_" + kv.Bucket()
			var scanned kvwatch.KeyScan
			call := func() error { return w.Check() }
			switch name {
			case "WaitCaughtUp":
				call = func() error { _, err := w.WaitCaughtUp(ctx, time.Hour); return err }
			case "confirmStream":
				call = func() error { timers.last(t, probeEvery).fire(); return nil }
			case "watch":
				call = func() error { return kvwatch.WatchUnder(w, ctx, kv) }
			case "drainScan's stream read":
				call = func() error {
					_, err := kvwatch.ScanExistingKeys(ctx, kv, jetstream.AllKeys, "caller loss", time.Hour, slog.New(slog.NewJSONHandler(logs, nil)), func(kvwatch.Entry) error { return nil })
					return err
				}
			case "drainScan":
				prefix = "$JS.API.CONSUMER.DELETE.KV_" + kv.Bucket() + "."
				// The scan returns before its watcher's stop; its ScanStops owner joins that stop,
				// whose consumer delete is the request the hold withholds.
				call = func() error {
					var stops kvwatch.ScanStops
					var err error
					scanned, err = kvwatch.ScanExistingKeys(stops.Context(ctx), kv, jetstream.AllKeys, "caller loss", time.Hour, slog.New(slog.NewJSONHandler(logs, nil)), func(kvwatch.Entry) error { return nil })
					stops.Wait()
					return err
				}
			}
			held := hold.Hold(prefix)
			answered := make(chan error, 1)
			go func() { answered <- call() }()
			testwait.Until(t, "a withheld reply on "+prefix, func() (bool, bool) {
				select {
				case <-held.Withheld():
					return true, true
				case err := <-answered:
					t.Fatalf("caller returned before the hold caught its reply: %v", err)
				default:
				}
				return false, false
			})
			hold.Cut()
			err = testwait.Receive(t, "the watcher call to return with reconnects refused", answered)
			if name == "confirmStream" || name == "drainScan" {
				if err != nil {
					t.Fatalf("caller answered %v", err)
				}
			} else if !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("caller answered %v, want the connection loss", err)
			}
			if name == "drainScan" && (scanned.Puts != 1 || !strings.Contains(logs.String(), bus.ErrRequestLostWithConnection.Error()) || !strings.Contains(logs.String(), `"level":"WARN"`)) {
				t.Fatalf("scan = %+v, log = %s; want its complete result and a WARN naming the lost stop", scanned, logs)
			}
			hold.Restore()
			testwait.Until(t, "the watcher client to reconnect", func() (string, bool) {
				return client.Connection().Status().String(), client.Connection().IsConnected()
			})
			if err := call(); err != nil {
				t.Fatalf("next call after reconnect: %v", err)
			}
			if name == "WaitCaughtUp" {
				if got, err := w.WaitCaughtUp(ctx, time.Hour); err != nil || !got.CaughtUp {
					t.Fatalf("next barrier = %+v, %v; want caught up", got, err)
				}
			}
			if w.Err() != nil || !into.has("kept") {
				t.Fatalf("after recovery: watcher error %v, kept key %v", w.Err(), into.has("kept"))
			}
		})
	}
}
