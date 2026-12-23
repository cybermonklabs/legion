package redeliver_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A sweep returns only once its index read's Stop, the delete of the consumer nats.go made for the
// watch, has returned, as it does for its scan of every record (scanOpenRecords): the listener
// closes its NATS client once its sweep loop has returned, and a delete still in flight then would
// be lost to that close.
func TestAContinuousSweepWaitsForItsFilteredScanStopBeforeItReturns(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		// Keep the core transport and every connection inside the bubble. The empty
		// stream response and held watcher isolate the sweep's ownership boundary.
		server, err := natsserver.NewServer(&natsserver.Options{
			DontListen: true, NoSigs: true, NoLog: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		server.Start()
		defer func() {
			server.Shutdown()
			server.WaitForShutdown()
		}()
		conn, err := natsgo.Connect(natsgo.DefaultURL,
			natsgo.InProcessServer(server), natsgo.NoReconnect(), natsgo.Name(t.Name()))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		const bucket = "filtered_stop"
		_, err = conn.Subscribe("$JS.API.STREAM.INFO.KV_"+bucket, func(m *natsgo.Msg) {
			// Both the stream-state read and every filtered key-list page are empty.
			if err := m.Respond([]byte(`{"config":{"name":"KV_filtered_stop"},"created":"2026-01-01T00:00:00Z","total":0,"state":{"messages":0,"first_seq":0,"last_seq":0,"subjects":{}},"cluster":{"leader":"empty-stream"}}`)); err != nil {
				t.Errorf("answer the empty stream read: %v", err)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		streams, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		updates := make(chan jetstream.KeyValueEntry, 1)
		updates <- nil
		watch := &filteredStopBucket{
			entered: make(chan struct{}), release: make(chan struct{}),
			stopped: make(chan struct{}), updates: updates,
		}
		var releasing sync.Once
		release := func() { releasing.Do(func() { close(watch.release) }) }
		defer release()
		state := bus.NewKeyValue(noSweepCursor{bucket: bucket}, watch, streams)
		sweeper := &redeliver.Sweeper{
			GitHub: noSweepDeliveries{}, Logger: slog.Default(),
			Open: func(context.Context) (bus.KeyValue, error) { return state, nil },
		}
		done := make(chan error, 1)
		go func() {
			_, err := sweeper.Sweep(context.Background())
			done <- err
		}()
		testwait.Receive(t, "the filtered scan's Stop to begin", watch.entered)
		// At quiescence Sweep either returned or waits for the held Stop.
		synctest.Wait()
		select {
		case err := <-done:
			t.Errorf("continuous Sweep returned while its filtered scan's Stop was held: %v; publisher shutdown can race the consumer delete", err)
			done <- err
		default:
		}
		release()
		if err := testwait.Receive(t, "the sweep to finish after its filtered scan's Stop", done); err != nil {
			t.Fatal(err)
		}
		select {
		case <-watch.stopped:
		default:
			t.Error("Sweep finished before its filtered scan's Stop returned")
		}
	})
}

// A first sweep reads its cursor, its listing progress, its hold and its back-fill marker through
// the legacy handle and finds none of them, and writes its back-fill marker and its cursor there,
// which land. The stream response and the watchers supply its two scans.
type noSweepCursor struct {
	natsgo.KeyValue
	bucket string
}

func (k noSweepCursor) Bucket() string { return k.bucket }
func (noSweepCursor) Get(string) (natsgo.KeyValueEntry, error) {
	return nil, natsgo.ErrKeyNotFound
}

// NewestFromLeader finds nothing either: the sweep reads its hold and gate from the leader.
func (noSweepCursor) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return nil, natsgo.ErrKeyNotFound
}
func (noSweepCursor) Put(string, []byte) (uint64, error)    { return 1, nil }
func (noSweepCursor) Create(string, []byte) (uint64, error) { return 1, nil }

type noSweepDeliveries struct{}

func (noSweepDeliveries) DeliveryPage(context.Context, githubapp.DeliveryStatus, string) (githubapp.DeliveryPage, error) {
	return githubapp.DeliveryPage{}, nil
}
func (noSweepDeliveries) Redeliver(context.Context, int64) error {
	return errors.New("a sweep of an empty listing must not request a redelivery")
}

type filteredStopBucket struct {
	jetstream.KeyValue
	entered chan struct{}
	release chan struct{}
	stopped chan struct{}
	updates chan jetstream.KeyValueEntry
}

func (k *filteredStopBucket) WatchFiltered(context.Context, []string, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return &filteredStopWatcher{bucket: k}, nil
}

// Watch is the back-fill's scan of every record, which a first sweep makes before its index read:
// it delivers no record and stops at once, so the index read's Stop is the only one held.
func (k *filteredStopBucket) Watch(context.Context, string, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	updates := make(chan jetstream.KeyValueEntry, 1)
	updates <- nil
	return &emptyWatcher{updates: updates}, nil
}

type emptyWatcher struct {
	updates chan jetstream.KeyValueEntry
	stop    sync.Once
}

func (w *emptyWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }
func (w *emptyWatcher) Stop() error {
	w.stop.Do(func() { close(w.updates) })
	return nil
}

type filteredStopWatcher struct{ bucket *filteredStopBucket }

func (w *filteredStopWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.bucket.updates }
func (w *filteredStopWatcher) Stop() error {
	close(w.bucket.entered)
	<-w.bucket.release
	close(w.bucket.updates)
	close(w.bucket.stopped)
	return nil
}
