// Package kvchunktest is what the tests of a store that lays its records out in chunks
// (internal/kvchunk) share: a NATS server with a small max payload, a reading of the chunks a
// bucket holds, and the bucket handles that stop a write at one of its steps.
package kvchunktest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// MaxPayload is the max payload of the server SmallPayloadNATS starts: far under the 1 MiB
// default, so a record of a few hundred kilobytes is past it, and the chunk size a writer reads
// from the connection is this server's and no constant's.
const MaxPayload = 64 << 10

// SmallPayloadNATS starts a NATS server of the test's own, with JetStream, whose max payload is
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// MaxPayload (SmallPayloadURL), and connects to it through a held bus client
// (bustest.HeldClient), which closes at the test's end: each deadline the bus arms itself for a
// bucket call on the connection (bus.RequestTimeout's 10 s, for a handle's open, a stream read and
// a read from the stream's leader) runs on that client's clock, which nothing moves before the
// test's give-up; a watcher's create waits its request wait, the time left to the give-up; and a
// write or read whose context names no deadline on a bucket handle opened on it, a chunk's write
// among them, waits that time too, as the client's request wait alone would give it
// (bus.WithJetStreamDefaultTimeout, jetStreamOptions), not the ten seconds a connection no client
// owns waits on the wall clock. The connection is a fixture's (bustest.Fixture),
// so a store opened on it creates the copied bucket it finds missing, since no listener creates
// one.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// MaxPayload (SmallPayloadURL), and connects to it. The connection is a fixture's
// (bustest.Fixture), so a store opened on it creates the copied bucket it finds missing,
// since no listener creates one.
=======
// MaxPayload (SmallPayloadURL), and connects to it. The connection is a fixture's
// (bustest.Fixture), so a store opened on it finds its provisioned bucket.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func SmallPayloadNATS(t *testing.T) *natsgo.Conn {
	t.Helper()
	conn := bustest.Fixture(bustest.HeldClient(t, SmallPayloadURL(t)).Connection())
	if got := conn.MaxPayload(); got != MaxPayload {
		t.Fatalf("the server's max payload is %d bytes, want %d", got, MaxPayload)
	}
	return conn
}

// SmallPayloadURL starts a NATS server of the test's own, with JetStream, whose max payload is
// MaxPayload, and returns its client URL, for a test that connects to it through a client of its
// own, such as a bus client's.
func SmallPayloadURL(t *testing.T) string {
	t.Helper()
	_, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\njetstream {}\n", MaxPayload), []string{"-js"}, true)
	return uri
}

// Topics is the wildcard `notifications.team.<label>.>` and count topics of about 300 bytes each
// under it, so 220 of them are past MaxPayload as a record. A registration that outgrows one
// message carries such a wildcard: one whose topics no wildcard covers has a session consumer
// filter past one message too, which the listener refuses, and a record of it has no view an
// earlier build can read in one message (store.ChunkedRecordView), which the store refuses.
func Topics(label string, count int) []string {
	topics := make([]string, 0, count+1)
	topics = append(topics, fmt.Sprintf("notifications.team.%s.>", label))
	for i := range count {
		topics = append(topics, fmt.Sprintf("notifications.team.%s.%04d-%s", label, i, strings.Repeat("x", 270)))
	}
	return topics
}

// LiveChunkKeys is the key of every chunk kv holds a value for, sorted, read by a scan of the
// bucket that names no key, so a chunk no record names is listed too.
func LiveChunkKeys(t *testing.T, kv natsgo.KeyValue) []string {
	t.Helper()
	var keys []string
	for key, op := range LiveKeys(t, kv) {
		if op == natsgo.KeyValuePut && kvchunk.IsChunkKey(key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// HeadLayout is the layout the head under key names, read from the bucket through kv, a raw
// handle, so no store's copy answers it. It fails the test unless that head is a manifest.
func HeadLayout(t *testing.T, kv natsgo.KeyValue, key string) kvchunk.Layout {
	t.Helper()
	head, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read %s's head from the bucket: %v", key, err)
	}
	layout, err := kvchunk.ReadLayout(head.Value())
	if err != nil || !layout.Chunked() {
		t.Fatalf("%s's head holds %.60q (%v), want a manifest", key, head.Value(), err)
	}
	return layout
}

// LiveKeys reads every key kv still holds a message for, and what that message is.
func LiveKeys(t *testing.T, kv natsgo.KeyValue) map[string]natsgo.KeyValueOp {
	t.Helper()
	watcher, err := kv.Watch(natsgo.AllKeys, natsgo.MetaOnly())
	if err != nil {
		t.Fatalf("watch the bucket: %v", err)
	}
	defer func() { _ = watcher.Stop() }()
	// The scan runs under the shared wait: one that ends with its nil returns the keys, one whose
	// channel closes before that nil fails, and one that never ends fails at the wait's give-up,
	// where the deferred Stop closes the channel and ends the scan's goroutine.
	ops := map[string]natsgo.KeyValueOp{}
	complete := false
	testwait.Returns(t, "the bucket's scan to deliver every key and its end", func() {
		for entry := range watcher.Updates() {
			if entry == nil {
				complete = true
				return
			}
			ops[entry.Key()] = entry.Operation()
		}
	})
	if !complete {
		t.Fatal("the bucket's scan ended before it had delivered every key")
	}
	return ops
}

// LeaderReadAnswer is the size of the answer the stream's leader sends to a read of key from bucket
// (STREAM.MSG.GET by last subject, the read bus.KeyValue.GetFromLeader makes): JSON carrying the
// value in base64, which a server enforcing its max payload on that hop - a leafnode connection
// does - takes only when it fits.
func LeaderReadAnswer(t *testing.T, conn *natsgo.Conn, bucket, key string) int {
	t.Helper()
	request := fmt.Sprintf(`{"last_by_subj":"$KV.%s.%s"}`, bucket, key)
	answer, err := conn.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.MSG.GET.KV_"+bucket, []byte(request))
	if err != nil {
		t.Fatalf("read %s from the stream's leader: %v", key, err)
	}
	if !strings.Contains(string(answer.Data), `"data":`) {
		t.Fatalf("the leader's answer to a read of %s carries no value: %.200s", key, answer.Data)
	}
	return len(answer.Data)
}

// Generations is the distinct generations chunk keys name.
func Generations(keys []string) []string {
	var generations []string
	for _, key := range keys {
		generation, _, ok := strings.Cut(strings.TrimPrefix(key, kvchunk.Prefix), ".")
		if ok && !slices.Contains(generations, generation) {
			generations = append(generations, generation)
		}
	}
	return generations
}

// HeadFailing is a bucket handle whose writes of one key fail as a connection lost under them
// does, so a write of that key's record stops between its chunks and its head: the crash of a
// writer at that step, which stores nothing more. A store sends that write under its caller's
// context (bus.KeyValue.CreateWithin, UpdateWithin, PutWithin), through the bucket's jetstream
// handle, so a test installs the handle's jetstream twin too (Watching).
type HeadFailing struct {
	natsgo.KeyValue
	Key string
}

func (kv *HeadFailing) Put(key string, value []byte) (uint64, error) {
	if key == kv.Key {
		return 0, natsgo.ErrConnectionClosed
	}
	return kv.KeyValue.Put(key, value)
}

func (kv *HeadFailing) Create(key string, value []byte) (uint64, error) {
	if key == kv.Key {
		return 0, natsgo.ErrConnectionClosed
	}
	return kv.KeyValue.Create(key, value)
}

func (kv *HeadFailing) Update(key string, value []byte, revision uint64) (uint64, error) {
	if key == kv.Key {
		return 0, natsgo.ErrConnectionClosed
	}
	return kv.KeyValue.Update(key, value, revision)
}

// Watching wraps inner, the bucket's jetstream handle, so that its writes of kv.Key fail as the
// legacy handle's do: a test installs both (bus.NewKeyValue(failing, failing.Watching(inner),
// streams)).
func (kv *HeadFailing) Watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return headFailingJetStream{KeyValue: inner, failing: kv}
}

// headFailingJetStream is HeadFailing's jetstream twin.
type headFailingJetStream struct {
	jetstream.KeyValue
	failing *HeadFailing
}

func (j headFailingJetStream) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	if key == j.failing.Key {
		return 0, natsgo.ErrConnectionClosed
	}
	return j.KeyValue.Put(ctx, key, value)
}

func (j headFailingJetStream) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if key == j.failing.Key {
		return 0, natsgo.ErrConnectionClosed
	}
	return j.KeyValue.Create(ctx, key, value, opts...)
}

func (j headFailingJetStream) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key == j.failing.Key {
		return 0, natsgo.ErrConnectionClosed
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

// ChunkFailing is a bucket handle whose write of the FailAt-th chunk and every chunk after it fails
// as a connection lost under them does, a crash between two chunks, when FailAt is above 0. Before
// each chunk write it runs Before, when set, which a case uses to move the store's clock. A store
// sends each chunk's create under its caller's context (bus.KeyValue.CreateWithin), through the
// bucket's jetstream handle, so a test installs the handle's jetstream twin too (Watching), and
// the chunks count as one through either. It intercepts Create alone, which a handle that counts
// nothing sends: a counting handle's create sends Update in its place (bus.KeyValue.CountingSends),
// which this handle neither counts nor fails, so a write it is to fail passes no counting series.
type ChunkFailing struct {
	natsgo.KeyValue
	Before  func()
	FailAt  int
	written int
}

func (kv *ChunkFailing) Create(key string, value []byte) (uint64, error) {
	if err := kv.chunkWritten(key); err != nil {
		return 0, err
	}
	return kv.KeyValue.Create(key, value)
}

// chunkWritten counts a create of key, through this handle or its jetstream twin, when key is a
// chunk's, runs Before, and answers the lost connection from the FailAt-th chunk on.
func (kv *ChunkFailing) chunkWritten(key string) error {
	if !kvchunk.IsChunkKey(key) {
		return nil
	}
	kv.written++
	if kv.Before != nil {
		kv.Before()
	}
	if kv.FailAt > 0 && kv.written >= kv.FailAt {
		return natsgo.ErrConnectionClosed
	}
	return nil
}

// Watching wraps inner, the bucket's jetstream handle, so that its chunk creates count with the
// legacy handle's and fail from the same FailAt-th chunk on: a test installs both
// (bus.NewKeyValue(failing, failing.Watching(inner), streams)).
func (kv *ChunkFailing) Watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return chunkFailingJetStream{KeyValue: inner, failing: kv}
}

// chunkFailingJetStream is ChunkFailing's jetstream twin.
type chunkFailingJetStream struct {
	jetstream.KeyValue
	failing *ChunkFailing
}

func (j chunkFailingJetStream) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if err := j.failing.chunkWritten(key); err != nil {
		return 0, err
	}
	return j.KeyValue.Create(ctx, key, value, opts...)
}
