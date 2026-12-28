package kvchunktest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const MaxPayload = 64 << 10

func SmallPayloadNATS(t *testing.T) *natsgo.Conn {
	t.Helper()
	conn := bustest.Fixture(bustest.HeldClient(t, SmallPayloadURL(t)).Connection())
	if got := conn.MaxPayload(); got != MaxPayload {
		t.Fatalf("the server's max payload is %d bytes, want %d", got, MaxPayload)
	}
	return conn
}

func SmallPayloadURL(t *testing.T) string {
	t.Helper()
	_, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\njetstream {}\n", MaxPayload), []string{"-js"}, true)
	return uri
}

func Topics(label string, count int) []string {
	topics := make([]string, 0, count+1)
	topics = append(topics, fmt.Sprintf("notifications.team.%s.>", label))
	for i := range count {
		topics = append(topics, fmt.Sprintf("notifications.team.%s.%04d-%s", label, i, strings.Repeat("x", 270)))
	}
	return topics
}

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

func LiveKeys(t *testing.T, kv natsgo.KeyValue) map[string]natsgo.KeyValueOp {
	t.Helper()
	watcher, err := kv.Watch(natsgo.AllKeys, natsgo.MetaOnly())
	if err != nil {
		t.Fatalf("watch the bucket: %v", err)
	}
	defer func() { _ = watcher.Stop() }()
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

func (kv *HeadFailing) Watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return headFailingJetStream{KeyValue: inner, failing: kv}
}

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

func (kv *ChunkFailing) Watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return chunkFailingJetStream{KeyValue: inner, failing: kv}
}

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
