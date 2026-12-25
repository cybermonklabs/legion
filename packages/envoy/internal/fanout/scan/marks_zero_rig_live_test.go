//go:build natslive

// The helpers partition 0's tests share: a world whose mark stores, wake-key, identity records and
// marks-on object each test sets as its case needs, the object's httptest stand-in, the reads of
// partition 0's keys at their leaders, and a watch of the keys in the order their writes landed.

package scan_test

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// objectStandIn is an httptest stand-in for Cloud Storage that answers each read of the marks-on
// object gs://marks/on with its status: 200 present, 404 absent, any other a failed read.
type objectStandIn struct {
	server *httptest.Server
	status atomic.Int64
	reads  atomic.Int64
}

func newObjectStandIn(t *testing.T, status int) *objectStandIn {
	t.Helper()
	o := &objectStandIn{}
	o.status.Store(int64(status))
	o.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.reads.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if status := int(o.status.Load()); status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"message":"` + http.StatusText(status) + `"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"storage#object","bucket":"marks","name":"on","generation":"1"}`))
	}))
	t.Cleanup(o.server.Close)
	return o
}

// reader is a marks-on object reader of setting against o, on a clock of its own each reader
// moves past its intervals at every read, so a change of the stand-in's answer reads at once.
func (o *objectStandIn) reader(t *testing.T, setting string) scan.MarksObject {
	t.Helper()
	r, err := marksobject.New(setting, option.WithEndpoint(o.server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("the marks-on object reader of %q: %v", setting, err)
	}
	t.Cleanup(func() { _ = r.Close() })
	clk := clocktest.New(time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	r.Pace(clk, time.Hour)
	return unpacedReader{r: r, clk: clk}
}

// unpacedReader reads the object afresh at every read.
type unpacedReader struct {
	r   *marksobject.Reader
	clk *clocktest.Fake
}

func (u unpacedReader) Read(ctx context.Context) (marksobject.State, error) {
	u.clk.Advance(2 * time.Hour)
	return u.r.Read(ctx)
}

func (u unpacedReader) None() bool { return u.r.None() }

// marksobjectNone is zeroOptions' object of the setting none.
const marksobjectNone = 0

// zeroOptions are a partition 0 test's world: its partitions, whether it makes the mark stores,
// plants wake-key, both ends-identity records and the reconciled state of a plain start, and the
// marks-on object's status, 0 for the setting none.
type zeroOptions struct {
	partitions uint32
	marks      bool
	wake       bool
	ends       bool
	reconciled bool
	object     int
	store      fanouttest.Options
}

// zeroWorld is a world with partition 0's keys as zeroOptions plant them and the object's
// stand-in.
type zeroWorld struct {
	*marksWorld
	object  *objectStandIn
	setting string
}

func startZeroWorld(t *testing.T, o zeroOptions) *zeroWorld {
	t.Helper()
	o.store.Marks = o.marks
	w := &zeroWorld{marksWorld: &marksWorld{world: startWorld(t, max(o.partitions, 1), o.store)}, object: newObjectStandIn(t, max(o.object, http.StatusOK)), setting: "gs://marks/on"}
	if o.object == 0 {
		w.setting = marksobject.SettingNone
	}
	if o.wake {
		w.wake = w.plantWakeKey(t)
	}
	if o.ends {
		ends := w.identityValue(t, w.streamIdentity(t, "KV_"+native.EndsBucket))
		w.put(t, native.FanoutBucket, native.EndsIdentityKey, ends)
		w.put(t, native.MarksBucket, native.EndsIdentityKey, ends)
	}
	if o.reconciled {
		w.plantReconciled(t)
	}
	w.owner = jetStream(t, w.rig.Connect(t, 1, w.rig.Owner))
	return w
}

// identityValue is an identity record naming id.
func (w *zeroWorld) identityValue(t *testing.T, id string) []byte {
	t.Helper()
	value, err := native.EncodeIdentityRecord(native.IdentityRecord{StreamID: id})
	if err != nil {
		t.Fatalf("encode an identity record: %v", err)
	}
	return value
}

// marks is the marks loop's configuration with setting, the rig's owner declared and the world's
// marks-on object reader.
func (w *zeroWorld) marks(t *testing.T, setting bool) *scan.MarksLoopConfig {
	t.Helper()
	return &scan.MarksLoopConfig{Setting: setting, OwnerLanes: []string{nativeaccounts.RigOwner}, MarksOnObject: w.object.reader(t, w.setting)}
}

// key is key's value in bucket at its leader with its revision; false where it holds none.
func (w *zeroWorld) key(t *testing.T, bucket, key string) ([]byte, uint64, bool) {
	t.Helper()
	stream := "KV_" + bucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+bucket+"."+key)
	switch {
	case errors.Is(err, bus.ErrNoMessage), errors.Is(err, bus.ErrNoStream):
		return nil, 0, false
	case err != nil:
		t.Fatalf("read %s of %s: %v", key, bucket, err)
	}
	if natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return nil, 0, false
	}
	return msg.Data, msg.Sequence, true
}

// reconciled is marks-reconciled, false where envoy_fanout holds none.
func (w *zeroWorld) reconciled(t *testing.T) (native.MarksReconciled, bool) {
	t.Helper()
	data, _, ok := w.key(t, native.FanoutBucket, native.MarksReconciledKey)
	if !ok {
		return native.MarksReconciled{}, false
	}
	m, err := native.DecodeMarksReconciled(data)
	if err != nil {
		t.Fatalf("decode marks-reconciled: %v", err)
	}
	return m, true
}

// generation is reconcile-gen with its revision, false where envoy_session_marks holds none.
func (w *zeroWorld) generation(t *testing.T) (native.ReconcileGen, uint64, bool) {
	t.Helper()
	data, seq, ok := w.key(t, native.MarksBucket, native.ReconcileGenKey)
	if !ok {
		return native.ReconcileGen{}, 0, false
	}
	g, err := native.DecodeReconcileGen(data)
	if err != nil {
		t.Fatalf("decode reconcile-gen: %v", err)
	}
	return g, seq, true
}

// identity is the stream identity the identity record key of bucket names, "" where it holds none.
func (w *zeroWorld) identity(t *testing.T, bucket, key string) string {
	t.Helper()
	data, _, ok := w.key(t, bucket, key)
	if !ok {
		return ""
	}
	if key == native.FanoutIdentityKey {
		rec, err := native.DecodeFanoutIdentityRecord(data)
		if err != nil {
			t.Fatalf("decode %s of %s: %v", key, bucket, err)
		}
		return rec.StreamID
	}
	rec, err := native.DecodeIdentityRecord(data)
	if err != nil {
		t.Fatalf("decode %s of %s: %v", key, bucket, err)
	}
	return rec.StreamID
}

// wakeKey is wake-key's value, false where envoy_fanout holds none or holds a value that does not
// decode, as a planted or unreadable key does.
func (w *zeroWorld) wakeKey(t *testing.T) (native.WakeKeyValue, bool) {
	t.Helper()
	data, _, ok := w.key(t, native.FanoutBucket, native.WakeKeyKey)
	if !ok {
		return native.WakeKeyValue{}, false
	}
	v, err := native.DecodeWakeKeyValue(data)
	return v, err == nil
}

// restoreWakes are the restore wakes on the owner's lane, each by its Nats-Msg-Id, oldest first.
func (w *zeroWorld) restoreWakes(t *testing.T) []laneMessage {
	t.Helper()
	var out []laneMessage
	for _, m := range w.lane(t) {
		if m.msg.MarksRestored != nil {
			out = append(out, m)
		}
	}
	return out
}

// awaitReconciled waits until marks-reconciled is want.
func (w *zeroWorld) awaitReconciled(t *testing.T, what string, want native.MarksReconciled) {
	t.Helper()
	testwait.Until(t, what, func() (native.MarksReconciled, bool) {
		m, ok := w.reconciled(t)
		return m, ok && m == want
	})
}

// plantFanout puts value at key of envoy_fanout as a writer other than fan-out does, and returns
// its revision.
func (w *zeroWorld) plantFanout(t *testing.T, key string, value []byte) uint64 {
	t.Helper()
	return w.put(t, native.FanoutBucket, key, value)
}

// plantedWakeKey is a wake-key value of fresh random bytes with first_wake_owed as owed.
func plantedWakeKey(t *testing.T, owed bool) []byte {
	t.Helper()
	v := native.WakeKeyValue{FirstWakeOwed: owed}
	if _, err := rand.Read(v.Key[:]); err != nil {
		t.Fatalf("draw wake-key: %v", err)
	}
	value, err := native.EncodeWakeKeyValue(v)
	if err != nil {
		t.Fatalf("encode wake-key: %v", err)
	}
	return value
}

// copyValue is a copy of a standing record of sid at n, as fan-out writes one.
func copyValue(t *testing.T, sid string, n uint64) []byte {
	t.Helper()
	rec := native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, N: n, PublicationID: strings.Repeat("a", 32),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: "s", Seq: 1},
		MarkedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "f"},
	}
	value, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	if err != nil {
		t.Fatalf("encode a copy of %s: %v", sid, err)
	}
	return value
}

// recordValue is a standing record of sid at n.
func recordValue(t *testing.T, sid string, n uint64) []byte {
	t.Helper()
	c, err := native.DecodeMarkCopy(copyValue(t, sid, n))
	if err != nil {
		t.Fatalf("decode a copy: %v", err)
	}
	value, err := native.EncodeMarkRecord(*c.Record)
	if err != nil {
		t.Fatalf("encode a record of %s: %v", sid, err)
	}
	return value
}

// plantedHolds are p's planted_key holds, by key.
func plantedHolds(p *scan.Partition) []string {
	var keys []string
	for _, h := range p.MarkStats().ReconcileHeld {
		if h.Step == "planted_key" {
			keys = append(keys, h.Key)
		}
	}
	return keys
}

// awaitPlanted waits until p's planted_key holds are want, in order.
func awaitPlanted(t *testing.T, p *scan.Partition, what string, want ...string) {
	t.Helper()
	slices.Sort(want)
	testwait.Until(t, what, func() ([]string, bool) {
		got := plantedHolds(p)
		return got, slices.Equal(got, want)
	})
}

// ownerKey is partition's owner key at envoy_fanout's leader with its revision.
func (w *zeroWorld) ownerKey(t *testing.T, partition uint32) (listenerwire.FanoutOwner, uint64, bool) {
	t.Helper()
	data, seq, ok := w.key(t, native.FanoutBucket, store.OwnerKey(partition))
	if !ok {
		return listenerwire.FanoutOwner{}, 0, false
	}
	o, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
	if err != nil {
		t.Fatalf("decode owner.%d: %v", partition, err)
	}
	return o, seq, true
}

// keyWrite is one write the watch saw land: its stream's key, its stored time and its value.
type keyWrite struct {
	key  string
	at   time.Time
	data []byte
}

// keyWatch records each write of the keys it watches, in envoy_session_marks and envoy_fanout, as
// the streams store them.
type keyWatch struct {
	mu     sync.Mutex
	writes []keyWrite
}

// watchKeys watches keys of bucket from now on, through an ordered consumer of the bucket's stream.
func (w *marksWorld) watchKeys(t *testing.T, kw *keyWatch, bucket string, keys ...string) {
	t.Helper()
	stream := "KV_" + bucket
	status, err := w.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	if err != nil {
		t.Fatalf("read %s's tail before its watch: %v", stream, err)
	}
	var filters []string
	for _, k := range keys {
		filters = append(filters, "$KV."+bucket+"."+k)
	}
	// A reset before the first delivery must retain the same observation boundary.
	c, err := w.ops.JetStream(stream).OrderedConsumer(testnats.Context(t), stream, jetstream.OrderedConsumerConfig{FilterSubjects: filters, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: status.LastSequence + 1})
	if err != nil {
		t.Fatalf("watch %v of %s: %v", keys, bucket, err)
	}
	cc, err := c.Consume(func(msg jetstream.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			return
		}
		kw.mu.Lock()
		defer kw.mu.Unlock()
		kw.writes = append(kw.writes, keyWrite{key: bucket + "/" + strings.TrimPrefix(msg.Subject(), "$KV."+bucket+"."), at: meta.Timestamp, data: msg.Data()})
	})
	if err != nil {
		t.Fatalf("consume the watch of %s: %v", bucket, err)
	}
	t.Cleanup(cc.Stop)
}

// seen are the writes the watch saw, in their stored order.
func (kw *keyWatch) seen() []keyWrite {
	kw.mu.Lock()
	defer kw.mu.Unlock()
	out := slices.Clone(kw.writes)
	slices.SortStableFunc(out, func(a, b keyWrite) int { return a.at.Compare(b.at) })
	return out
}

// keys are the keys of the writes the watch saw, in their stored order.
func (kw *keyWatch) keys() []string {
	var out []string
	for _, w := range kw.seen() {
		out = append(out, w.key)
	}
	return out
}

// running is a partition a test started: its proxy, which its connection and its pinned connection
// go through; its crash, which severs both connections and then ends its run and closes it, as a
// crashed process leaves them; and crashed, closed once both are severed, so a hook that holds a
// step until then lets the step go on only into closed connections.
type running struct {
	*scan.Partition
	proxy   *testnats.Proxy
	crash   func()
	crashed chan struct{}
}

// start activates partition of cfg on member through a proxy of its own, which before may set up
// first, and runs it until the test ends or it crashes.
func (w *zeroWorld) start(t *testing.T, member int, cfg scan.Config, partition uint32, before func(*testnats.Proxy)) *running {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, member)
	if before != nil {
		before(proxy)
	}
	p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), partition)
	if err != nil {
		t.Fatalf("activate partition %d as %s: %v", partition, cfg.Holder, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	r := &running{Partition: p, proxy: proxy, crashed: make(chan struct{})}
	var once sync.Once
	stop := func(crashed bool) {
		once.Do(func() {
			if crashed {
				proxy.RefuseConnects()
				conn.Close()
				close(r.crashed)
			}
			cancel()
			_ = testwait.Receive(t, "partition's run to end", done)
			p.Close()
			proxy.Restore()
		})
	}
	r.crash = func() { stop(true) }
	t.Cleanup(func() { stop(false) })
	return r
}

// decodeOwner decodes an owner key's value.
func decodeOwner(data []byte) (listenerwire.FanoutOwner, error) {
	return listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
}

// requireNever fails the test where happened answers true at any of its reads, each tenth of a
// second for d.
func requireNever(t *testing.T, d time.Duration, what string, happened func() (string, bool)) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if got, ok := happened(); ok {
			t.Fatalf("%s: %s", what, got)
		}
	}
}
