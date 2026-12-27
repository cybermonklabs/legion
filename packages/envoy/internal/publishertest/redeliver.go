package publishertest

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/redeliverystate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooktest"
)

// RedeliveryState runs the production state operations over a test bucket.
type RedeliveryState struct {
	state  *redeliverystate.State
	bucket bus.KeyValue
	client *bus.Client
	counts *redeliveryWatches
}

// OpenRedeliveryState opens the sweep's state on a publisher owned by the fixture.
func OpenRedeliveryState(t testing.TB, urls []string, environment func(string) (string, bool), inboxPrefix string, replicas int, retention time.Duration) *RedeliveryState {
	t.Helper()
	if environment == nil {
		environment = func(string) (string, bool) { return "", false }
	}
	publisher, err := envoybus.ConnectPublisher(t.Name(), urls, environment, inboxPrefix, envoybus.PublisherClocks{})
	if err != nil {
		t.Fatalf("publishertest: connect redelivery publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	testwait.Eventually(t, "the redelivery publisher connection", publisher.Connected)
	return openRedeliveryState(t, requireClient(t, publisher), replicas, retention)
}

// OpenReconnectingRedeliveryState uses a 10 ms reconnect delay for connection-loss tests.
func OpenReconnectingRedeliveryState(t testing.TB, urls []string, retention time.Duration) *RedeliveryState {
	t.Helper()
	client, err := bus.Connect(urls, bus.WithName(t.Name()), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("publishertest: connect redelivery publisher: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return openRedeliveryState(t, client, 1, retention)
}

func openRedeliveryState(t testing.TB, client *bus.Client, replicas int, retention time.Duration) *RedeliveryState {
	t.Helper()
	bucket, err := client.OpenRedeliveryBucket(t.Context(), replicas, retention)
	if err != nil {
		t.Fatalf("publishertest: open redelivery state: %v", err)
	}
	return wrapRedeliveryState(bucket, client, new(redeliveryWatches))
}

// TryRedeliveryState returns the open error after establishing the publisher's connection.
func TryRedeliveryState(t testing.TB, wait time.Duration, urls []string, environment func(string) (string, bool), inboxPrefix string, replicas int, retention time.Duration) error {
	t.Helper()
	publisher, err := envoybus.ConnectPublisher(t.Name(), urls, environment, inboxPrefix, envoybus.PublisherClocks{})
	if err != nil {
		t.Fatalf("publishertest: connect redelivery open control: %v", err)
	}
	defer publisher.Close()
	testwait.Eventually(t, "the redelivery open control's connection", publisher.Connected)
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	_, err = publisher.OpenRedeliveryState(ctx, replicas, retention)
	return err
}

func wrapRedeliveryState(bucket bus.KeyValue, client *bus.Client, counts *redeliveryWatches) *RedeliveryState {
	watched := bus.NewKeyValue(bucket.Legacy(), &countedRedeliveryBucket{KeyValue: bucket.WatchHandle(), counts: counts}, bucket.Streams())
	return &RedeliveryState{state: redeliverystate.New(watched), bucket: bucket, client: client, counts: counts}
}

// Get reads a stored entry through the production key wrapper.
func (s *RedeliveryState) Get(key string) (envoybus.RedeliveryEntry, error) {
	entry, err := s.state.Get(key)
	return envoybus.RedeliveryEntry{Key: entry.Key, Value: entry.Value, Revision: entry.Revision}, err
}

// Create writes a new entry through the production key wrapper.
func (s *RedeliveryState) Create(key string, value []byte) (uint64, error) {
	return s.state.Create(key, value)
}

// Update replaces the given revision through the production key wrapper.
func (s *RedeliveryState) Update(key string, value []byte, revision uint64) (uint64, error) {
	return s.state.Update(key, value, revision)
}

// Put writes an entry through the production key wrapper.
func (s *RedeliveryState) Put(key string, value []byte) (uint64, error) {
	return s.state.Put(key, value)
}

// Delete marks an entry deleted through the production key wrapper.
func (s *RedeliveryState) Delete(key string) error { return s.state.Delete(key) }

// RefusesRead reports the production key validation for a read.
func (s *RedeliveryState) RefusesRead(key string) error { return s.state.RefusesRead(key) }

// RefusesWrite reports the production key validation for a write.
func (s *RedeliveryState) RefusesWrite(key string) error { return s.state.RefusesWrite(key) }

// ScanRecords runs the production record scan and waits for its watch to stop.
func (s *RedeliveryState) ScanRecords(keys string, log *slog.Logger, visit func(envoybus.RedeliveryEntry) error) error {
	return s.state.ScanRecords(keys, log, redeliveryVisitor(visit))
}

// ScanPending runs the production filtered scan and waits for its watch to stop.
func (s *RedeliveryState) ScanPending(filters []string, log *slog.Logger, visit func(envoybus.RedeliveryEntry) error) (int, error) {
	return s.state.ScanPending(filters, log, redeliveryVisitor(visit))
}

func redeliveryVisitor(visit func(envoybus.RedeliveryEntry) error) func(redeliverystate.Entry) error {
	return func(entry redeliverystate.Entry) error {
		return visit(envoybus.RedeliveryEntry{Key: entry.Key, Value: entry.Value, Revision: entry.Revision})
	}
}

// Values reads the bucket without counting inspection as a sweep's scan.
func (s *RedeliveryState) Values(t testing.TB) map[string][]byte {
	t.Helper()
	values := map[string][]byte{}
	if err := redeliverystate.New(s.bucket).ScanRecords(">", slog.Default(), func(entry redeliverystate.Entry) error {
		values[entry.Key] = slices.Clone(entry.Value)
		return nil
	}); err != nil {
		t.Fatalf("publishertest: read redelivery state: %v", err)
	}
	return values
}

// Keys reads the stored keys without counting inspection as a sweep's scan.
func (s *RedeliveryState) Keys(t testing.TB) []string {
	t.Helper()
	var keys []string
	var stops kvwatch.ScanStops
	_, err := kvwatch.ScanExistingKeys(stops.Context(context.Background()), s.bucket, ">", "redelivery state", kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
		keys = append(keys, entry.Key)
		return nil
	}, kvwatch.ScanMetaOnly())
	stops.Wait()
	if err != nil {
		t.Fatalf("publishertest: read redelivery state keys: %v", err)
	}
	return keys
}

// AwaitReplicas waits for the bucket to hold the requested number of settled copies.
func (s *RedeliveryState) AwaitReplicas(t testing.TB, replicas int) {
	t.Helper()
	testnats.AwaitStreamCopies(t, s.client.JS(), "KV_"+s.bucket.Bucket(), replicas)
}

// Seal seals the backing stream so that subsequent writes fail at the server.
func (s *RedeliveryState) Seal(ctx context.Context) error {
	return testnats.SealStream(ctx, s.bucket.Streams(), "KV_"+s.bucket.Bucket())
}

// ConnectionState reports status without exposing the fixture's connection.
func (s *RedeliveryState) ConnectionState() (string, bool) {
	conn := s.client.Connection()
	return conn.Status().String(), conn.IsConnected()
}

// Refuse injects a bucket failure below the production validation and error wrapper.
func (s *RedeliveryState) Refuse(call, keyPrefix string, err error, when func() bool) *RedeliveryState {
	bucket := bus.NewKeyValue(redeliveryFault{KeyValue: s.bucket.Legacy(), call: call, prefix: keyPrefix, err: err, when: when}, s.bucket.WatchHandle(), s.bucket.Streams())
	return wrapRedeliveryState(bucket, s.client, s.counts)
}

// AfterUpdate calls fn after a successful underlying update, before its result reaches the wrapper.
func (s *RedeliveryState) AfterUpdate(fn func(key string, value []byte)) *RedeliveryState {
	bucket := bus.NewKeyValue(redeliveryAfterUpdate{KeyValue: s.bucket.Legacy(), after: fn}, s.bucket.WatchHandle(), s.bucket.Streams())
	return wrapRedeliveryState(bucket, s.client, s.counts)
}

type redeliveryFault struct {
	natsgo.KeyValue
	call, prefix string
	err          error
	when         func() bool
}

func (f redeliveryFault) refuses(call, key string) bool {
	return f.call == call && strings.HasPrefix(key, f.prefix) && (f.when == nil || f.when())
}
func (f redeliveryFault) Get(key string) (natsgo.KeyValueEntry, error) {
	if f.refuses("Get", key) {
		return nil, f.err
	}
	return f.KeyValue.Get(key)
}
func (f redeliveryFault) Create(key string, value []byte) (uint64, error) {
	if f.refuses("Create", key) {
		return 0, f.err
	}
	return f.KeyValue.Create(key, value)
}
func (f redeliveryFault) Update(key string, value []byte, revision uint64) (uint64, error) {
	if f.refuses("Update", key) {
		return 0, f.err
	}
	return f.KeyValue.Update(key, value, revision)
}
func (f redeliveryFault) Put(key string, value []byte) (uint64, error) {
	if f.refuses("Put", key) {
		return 0, f.err
	}
	return f.KeyValue.Put(key, value)
}
func (f redeliveryFault) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if f.refuses("Delete", key) {
		return f.err
	}
	return f.KeyValue.Delete(key, opts...)
}

type redeliveryAfterUpdate struct {
	natsgo.KeyValue
	after func(string, []byte)
}

func (s redeliveryAfterUpdate) Update(key string, value []byte, revision uint64) (uint64, error) {
	next, err := s.KeyValue.Update(key, value, revision)
	if err == nil {
		s.after(key, value)
	}
	return next, err
}

type redeliveryWatches struct {
	mu              sync.Mutex
	whole, filtered int
}

type countedRedeliveryBucket struct {
	jetstream.KeyValue
	counts *redeliveryWatches
}

func (s *countedRedeliveryBucket) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	s.counts.mu.Lock()
	s.counts.whole++
	s.counts.mu.Unlock()
	return s.KeyValue.Watch(ctx, keys, opts...)
}
func (s *countedRedeliveryBucket) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	s.counts.mu.Lock()
	s.counts.filtered++
	s.counts.mu.Unlock()
	return s.KeyValue.WatchFiltered(ctx, keys, opts...)
}

// WatchCounts reports underlying whole and filtered watch operations.
func (s *RedeliveryState) WatchCounts() (whole, filtered int) {
	s.counts.mu.Lock()
	defer s.counts.mu.Unlock()
	return s.counts.whole, s.counts.filtered
}

// RedeliveryScanStop holds a filtered watch's Stop until Release is called.
type RedeliveryScanStop struct {
	Entered <-chan struct{}
	Stopped <-chan struct{}
	release func()
	close   func()
}

// Release lets the underlying filtered watch's Stop return.
func (s *RedeliveryScanStop) Release() { s.release() }

// Close releases Stop and closes the in-process server and connection.
func (s *RedeliveryScanStop) Close() { s.close() }

// HoldRedeliveryScanStop creates an empty state whose filtered scan's Stop is held inside a synctest bubble.
func HoldRedeliveryScanStop(t testing.TB) (*RedeliveryState, *RedeliveryScanStop) {
	t.Helper()
	server, err := natsserver.NewServer(&natsserver.Options{DontListen: true, NoSigs: true, NoLog: true})
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	shutdown := sync.OnceFunc(func() { server.Shutdown(); server.WaitForShutdown() })
	t.Cleanup(shutdown)
	conn, err := natsgo.Connect(natsgo.DefaultURL, natsgo.InProcessServer(server), natsgo.NoReconnect(), natsgo.Name(t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	const bucket = "filtered_stop"
	_, err = conn.Subscribe("$JS.API.STREAM.INFO.KV_"+bucket, func(m *natsgo.Msg) {
		if err := m.Respond([]byte(`{"config":{"name":"KV_filtered_stop"},"created":"2026-01-01T00:00:00Z","total":0,"state":{"messages":0,"first_seq":0,"last_seq":0,"subjects":{}},"cluster":{"leader":"empty-stream"}}`)); err != nil {
			t.Errorf("answer the empty stream read: %v", err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	streams, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	updates := make(chan jetstream.KeyValueEntry, 1)
	updates <- nil
	watch := &heldRedeliveryBucket{entered: make(chan struct{}), release: make(chan struct{}), stopped: make(chan struct{}), updates: updates}
	release := sync.OnceFunc(func() { close(watch.release) })
	closeFixture := sync.OnceFunc(func() { release(); conn.Close(); shutdown() })
	t.Cleanup(closeFixture)
	state := wrapRedeliveryState(bus.NewKeyValue(emptyRedeliveryBucket{bucket: bucket}, watch, streams), nil, new(redeliveryWatches))
	return state, &RedeliveryScanStop{Entered: watch.entered, Stopped: watch.stopped, release: release, close: closeFixture}
}

type emptyRedeliveryBucket struct {
	natsgo.KeyValue
	bucket string
}

func (s emptyRedeliveryBucket) Bucket() string { return s.bucket }
func (emptyRedeliveryBucket) Get(string) (natsgo.KeyValueEntry, error) {
	return nil, natsgo.ErrKeyNotFound
}

type heldRedeliveryBucket struct {
	jetstream.KeyValue
	entered, release, stopped chan struct{}
	updates                   chan jetstream.KeyValueEntry
}

func (s *heldRedeliveryBucket) WatchFiltered(context.Context, []string, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return &heldRedeliveryWatcher{bucket: s}, nil
}

type heldRedeliveryWatcher struct{ bucket *heldRedeliveryBucket }

func (w *heldRedeliveryWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.bucket.updates }
func (w *heldRedeliveryWatcher) Stop() error {
	close(w.bucket.entered)
	<-w.bucket.release
	close(w.bucket.updates)
	close(w.bucket.stopped)
	return nil
}

// WebhookPublisher returns listener publication behavior on the test publisher's connection.
func WebhookPublisher(t testing.TB, publisher *envoybus.Publisher) webhooktest.Publisher {
	t.Helper()
	return webhookPublisher{client: requireClient(t, publisher)}
}

type webhookPublisher struct{ client *bus.Client }

func (p webhookPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	return p.client.PublishEachWithin(ctx, item, published)
}

func (p webhookPublisher) MaxPayload(ctx context.Context) (int64, bool) {
	return p.client.MaxPayload(ctx)
}

// StoredDedupeKeys reads the envelope keys stored for subject on the publisher's connection.
func StoredDedupeKeys(t testing.TB, publisher *envoybus.Publisher, subject string) []string {
	t.Helper()
	client := requireClient(t, publisher)
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("publishertest: stream info for %s: %v", subject, err)
	}
	held := int(info.State.Subjects[subject])
	keys := make([]string, 0, held)
	if held == 0 {
		return keys
	}
	sub, err := client.JS().SubscribeSync(subject, natsgo.BindStream(bus.Stream), natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("publishertest: read %s: %v", subject, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	ctx := testwait.Context(t)
	for range held {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("publishertest: read message %d of %d on %s: %v", len(keys)+1, held, subject, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("publishertest: decode message on %s: %v", subject, err)
		}
		keys = append(keys, item.DedupeKey)
	}
	return keys
}
