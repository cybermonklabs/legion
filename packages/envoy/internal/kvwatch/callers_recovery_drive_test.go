package kvwatch_test

import (
	"context"
	"errors"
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

// A watcher's Rewatch run as the bus's reconnect hook, as the listener runs it
// (cmd/listener's hookListenerKVWatchers), whose watch lost its read of the bucket's stream with
// the connection answers the failed watch while the connection is still down, so the run ends at
// the drop; the bus keeps the hooks due after a run its connection's loss ended, and the run the
// reconnect brings rewatches the bucket, reading it again (Watcher.Rewatch, watch; internal/bus's
// onReconnect and rewatch). Each run's Rewatch waits until the row lets it go, so the proxy
// withholds only that Rewatch's requests: its open's legacy lookup and its handle's open, each one
// STREAM.INFO of the bucket's stream, which the row passes on, and then the watch's own read of the
// stream, which the row holds and cuts the connection under, refusing every reconnect until the
// Rewatch has answered.
//
// The controls are Rewatch answering nil for a watch that failed, at which the row fails at its
// check of the first run's answer, and Rewatch making no new read once a watch of it has failed,
// so the run the reconnect brings answers nil and moves nothing to the new connection, at which
// the row fails at its check that that run began a read of the bucket. A watch that installs
// begins its read (the cache's BeginRead) before Rewatch returns, so that check reads the cache
// at once.
func TestARewatchWhoseStreamReadLostItsConnectionIsMadeAgainByTheReconnectsHookRun(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	t.Cleanup(proxy.Restore)
	client := bustest.HeldClient(t, proxy.URL(), bus.WithReconnectWait(10*time.Millisecond))
	conn := client.Connection()
	js, err := bus.JetStreamOn(conn, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.EnsureKeyValue(testwait.Context(t), conn, js, &natsgo.KeyValueConfig{Bucket: "kvwatch-rewatch-lost"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put("kept", []byte("value")); err != nil {
		t.Fatal(err)
	}
	into := newSeen()
	w := kvwatch.New("rewatch loss", kv, into, kvwatch.WithAfterFunc((&pending{}).afterFunc()), kvwatch.WithRequestWait(bustest.AnsweredWait(t)))
	t.Cleanup(w.Stop)
	w.Start()
	testwait.Until(t, "the watcher's first complete read", func() (bool, bool) { return w.Following(), w.Following() })
	reads := len(into.completions())

	began := make(chan struct{}, 2)
	goOn := make(chan struct{}, 2)
	answers := make(chan error, 2)
	client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
		select {
		case began <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-goOn:
		case <-ctx.Done():
			return ctx.Err()
		}
		err := w.Rewatch(ctx, conn)
		answers <- err
		return err
	})
	disconnect := func() {
		proxy.Cut()
		testwait.Until(t, "the client to leave its connection once the proxy was cut", func() (string, bool) {
			return conn.Status().String(), !conn.IsConnected()
		})
	}

	disconnect()
	proxy.Restore()
	testwait.Receive(t, "the run of the hooks the reconnect brought to begin", began)
	streamRead := "$JS.API.STREAM.INFO.KV_kvwatch-rewatch-lost"
	gate := proxy.Withhold(streamRead, "")
	goOn <- struct{}{}
	for _, passed := range []string{"the Rewatch's legacy lookup of the bucket", "the Rewatch's open of the bucket's handle"} {
		testwait.Receive(t, passed, gate.Held())
		next := proxy.Withhold(streamRead, "")
		gate.Release()
		gate = next
	}
	testwait.Receive(t, "the watch's read of the bucket's stream", gate.Held())
	disconnect()
	gate.Release()
	lost := testwait.Receive(t, "the first run's Rewatch to answer while every reconnect is refused", answers)
	if lost == nil || !strings.HasPrefix(lost.Error(), "watch rewatch loss KV bucket: ") ||
		!errors.Is(lost, bus.ErrRequestLostWithConnection) && !errors.Is(lost, context.Canceled) {
		t.Fatalf("the Rewatch whose watch lost its read of the stream answered %v, want the watch's failure: the drop's loss, or the end of the run the drop ended", lost)
	}
	direct := testnats.Connect(t, url)
	directJS, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := directJS.KeyValue("kvwatch-rewatch-lost")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put("written-while-down", []byte("value")); err != nil {
		t.Fatal(err)
	}

	begun := len(into.reads())
	proxy.Restore()
	testwait.Receive(t, "the run of the hooks the reconnect after the drop brought to begin", began)
	goOn <- struct{}{}
	if err := testwait.Receive(t, "the second run's Rewatch to answer", answers); err != nil {
		t.Fatalf("the Rewatch of the run the reconnect after the drop brought answered %v, want nil", err)
	}
	if len(into.reads()) <= begun {
		t.Fatalf("the Rewatch of the run the reconnect after the drop brought answered nil and began no read of the bucket on the new connection: %d reads begun, as many as before it", begun)
	}
	testwait.Until(t, "the read of the bucket the second run's Rewatch began to complete", func() (int, bool) {
		completed := len(into.completions())
		return completed, completed > reads
	})
	if w.Err() != nil || !w.Following() || !into.has("kept") || !into.has("written-while-down") {
		t.Fatalf("after the run that rewatched: watcher error %v, following %v, kept %v, written while down %v; want the bucket read again whole", w.Err(), w.Following(), into.has("kept"), into.has("written-while-down"))
	}
}
