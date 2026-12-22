package kvchunk_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// chunkLossRig is one bucket of a row of TestEveryChunkCallLostWithItsConnectionAnswersTheLoss:
// kv is its handle on a client that connects through a hold (testnats.ReplyHold), so the row can
// lose the reply of one call with its connection, and raw a handle on a connection of the row's
// own, past the hold, that reads what the bucket holds.
type chunkLossRig struct {
	hold   *testnats.ReplyHold
	conn   *nats.Conn
	bucket string
	kv     bus.KeyValue
	raw    nats.KeyValue
	ctx    context.Context
}

func newChunkLossRig(t *testing.T, uri, bucket string) *chunkLossRig {
	t.Helper()
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	direct := testnats.Connect(t, uri)
	t.Cleanup(direct.Close)
	directJS, err := direct.JetStream()
	if err != nil {
		t.Fatalf("jetstream past the hold: %v", err)
	}
	raw, err := directJS.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket past the hold: %v", err)
	}
	return &chunkLossRig{hold: hold, conn: conn, bucket: bucket, kv: kv, raw: raw, ctx: testwait.Context(t)}
}

// chunkLossRecord is past one message of kvchunktest.MaxPayload, so a write lays it out in chunks.
var chunkLossRecord = []byte(`{"topics":["` + strings.Repeat("x", 3*kvchunktest.MaxPayload) + `"]}`)

// write writes chunkLossRecord under key, its head a put.
func (r *chunkLossRig) write(key string) (kvchunk.Written, error) {
	return kvchunk.Write(r.ctx, r.kv, key, chunkLossRecord, nil, kvchunk.Layout{}, func(_ context.Context, _ bus.KeyValue, head []byte) (uint64, error) {
		return r.kv.Put(key, head)
	}, time.Now, slog.Default(), "record", nil)
}

// stored writes chunkLossRecord under key and requires it stored in chunks.
func (r *chunkLossRig) stored(t *testing.T, key string) kvchunk.Written {
	t.Helper()
	written, err := r.write(key)
	if err != nil || !written.Stored || !written.Layout.Chunked() {
		t.Fatalf("a write of %s: %+v (%v), want the record stored in chunks", key, written, err)
	}
	return written
}

// lose holds the replies to the requests on prefix, runs call, waits until the hold has withheld
// its reply, cuts the connection, and returns call's answer, which must come while the hold still
// refuses every reconnect: a call that answered only once its connection was back never answers,
// and the row gives up. Then it restores the hold and waits for the client to reconnect, for what
// the row does next.
func (r *chunkLossRig) lose(t *testing.T, prefix string, call func() error) error {
	t.Helper()
	held := r.hold.Hold(prefix)
	answered := make(chan error, 1)
	go func() { answered <- call() }()
	testwait.Until(t, "the hold to withhold the reply of a request on "+prefix, func() (struct{}, bool) {
		select {
		case <-held.Withheld():
			return struct{}{}, true
		case err := <-answered:
			t.Fatalf("the call answered %v before the hold withheld a reply on %s", err, prefix)
		default:
		}
		return struct{}{}, false
	})
	r.hold.Cut()
	err := testwait.Receive(t, "the answer of the call whose reply on "+prefix+" the drop lost", answered)
	r.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	return err
}

// requireLoss requires err to be the loss of a request with its connection.
func requireLoss(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s answered %v, want bus.ErrRequestLostWithConnection", what, err)
	}
}

// Every call kvchunk makes of a bucket (bus.BoundedOn) whose reply the drop of its connection lost
// answers its caller the loss while the connection is still down, and the caller's next call, once
// the connection is back, does what the lost one did not: Read answers the loss of a chunk's read
// (its caller, a store's decode or a session's principal clear, answers it in turn), Write the
// loss of a chunk's create and of its head and deletes none of its chunks, since what it sent may
// have landed, Delete logs the loss at WARN and leaves its chunks to the collection, Collect
// answers it with nothing collected, and PurgeMarkers answers the loss of its stream's open and of
// a purge. Each row's hold withholds one reply, then cuts the connection and refuses every
// reconnect until the call has answered, so a call that waited for the reconnect never answers and
// the row gives up.
func TestEveryChunkCallLostWithItsConnectionAnswersTheLoss(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\njetstream {}\n", kvchunktest.MaxPayload), []string{"-js"}, true)
	chunks := func(r *chunkLossRig) string { return "$KV." + r.bucket + "." + kvchunk.Prefix }
	for _, row := range []struct {
		name, bucket string
		run          func(t *testing.T, r *chunkLossRig)
	}{
		{"Read of a chunk", "kvchunk_loss_read", func(t *testing.T, r *chunkLossRig) {
			r.stored(t, "read")
			head, err := r.raw.Get("read")
			if err != nil {
				t.Fatalf("read the head: %v", err)
			}
			read := func() ([]byte, error) {
				value, _, _, err := kvchunk.Read(r.ctx, r.kv, "read", head.Value(), head.Revision())
				return value, err
			}
			requireLoss(t, "a read whose chunk read the drop lost", r.lose(t, "$JS.API.STREAM.MSG.GET.KV_"+r.bucket, func() error {
				_, err := read()
				return err
			}))
			if value, err := read(); err != nil || !slices.Equal(value, chunkLossRecord) {
				t.Fatalf("the read made again once the connection was back answered %d bytes (%v), want the record", len(value), err)
			}
		}},
		{"Write of a chunk", "kvchunk_loss_chunk", func(t *testing.T, r *chunkLossRig) {
			requireLoss(t, "a write whose chunk create the drop lost", r.lose(t, chunks(r), func() error {
				_, err := r.write("chunked")
				return err
			}))
			if live := kvchunktest.LiveChunkKeys(t, r.raw); len(live) != 1 {
				t.Fatalf("after the lost chunk create the bucket holds the chunks %v, want the one the server took, left to the collection", live)
			}
			if _, err := r.raw.Get("chunked"); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("after the lost chunk create a read of the head answered %v, want nats.ErrKeyNotFound", err)
			}
			r.stored(t, "chunked")
		}},
		{"Write of the head", "kvchunk_loss_head", func(t *testing.T, r *chunkLossRig) {
			requireLoss(t, "a write whose head the drop lost", r.lose(t, "$KV."+r.bucket+".headed", func() error {
				_, err := r.write("headed")
				return err
			}))
			want := slices.Sorted(slices.Values(kvchunktest.HeadLayout(t, r.raw, "headed").Keys()))
			if live := kvchunktest.LiveChunkKeys(t, r.raw); !slices.Equal(live, want) {
				t.Fatalf("after the lost head the bucket holds the chunks %v, want every chunk the landed head names, %v", live, want)
			}
		}},
		{"Delete", "kvchunk_loss_delete", func(t *testing.T, r *chunkLossRig) {
			keys := r.stored(t, "deleted").Layout.Keys()
			logs := &logtest.Buffer{}
			if err := r.lose(t, chunks(r), func() error {
				kvchunk.Delete(r.ctx, r.kv, keys, slog.New(slog.NewTextHandler(logs, nil)), "record", "deleted", nil)
				return nil
			}); err != nil {
				t.Fatalf("Delete answered %v", err)
			}
			if lines := logs.Lines("chunks of a record are left to the store's collection"); !strings.Contains(lines, "level=WARN") ||
				!strings.Contains(lines, bus.ErrRequestLostWithConnection.Error()) {
				t.Fatalf("a delete whose chunk delete the drop lost logged %q, want a WARN naming %q", logs.String(), bus.ErrRequestLostWithConnection)
			}
			if collected, err := kvchunk.Collect(r.ctx, r.kv, keys, nil); err != nil || collected != len(keys) {
				t.Fatalf("the collection once the connection was back collected %d of %d chunks (%v)", collected, len(keys), err)
			}
		}},
		{"Collect", "kvchunk_loss_collect", func(t *testing.T, r *chunkLossRig) {
			keys := r.stored(t, "collected").Layout.Keys()
			collected := -1
			requireLoss(t, "a collection whose chunk delete the drop lost", r.lose(t, chunks(r), func() error {
				var err error
				collected, err = kvchunk.Collect(r.ctx, r.kv, keys, nil)
				return err
			}))
			if collected != 0 {
				t.Fatalf("the collection whose first delete the drop lost reported %d collected, want 0", collected)
			}
			if collected, err := kvchunk.Collect(r.ctx, r.kv, keys, nil); err != nil || collected != len(keys) {
				t.Fatalf("the collection made again once the connection was back collected %d of %d chunks (%v)", collected, len(keys), err)
			}
			if live := kvchunktest.LiveChunkKeys(t, r.raw); len(live) != 0 {
				t.Fatalf("after the collection the bucket holds the chunks %v, want none", live)
			}
		}},
		{"PurgeMarkers' stream open", "kvchunk_loss_purge_open", func(t *testing.T, r *chunkLossRig) {
			keys := r.markers(t)
			requireLoss(t, "a purge whose stream open the drop lost", r.lose(t, "$JS.API.STREAM.INFO.KV_"+r.bucket, func() error {
				_, err := kvchunk.PurgeMarkers(r.ctx, r.kv, keys)
				return err
			}))
			r.purged(t, keys)
		}},
		{"PurgeMarkers' purge", "kvchunk_loss_purge", func(t *testing.T, r *chunkLossRig) {
			keys := r.markers(t)
			purged := -1
			requireLoss(t, "a purge whose purge the drop lost", r.lose(t, "$JS.API.STREAM.PURGE.KV_"+r.bucket, func() error {
				var err error
				purged, err = kvchunk.PurgeMarkers(r.ctx, r.kv, keys)
				return err
			}))
			if purged != 0 {
				t.Fatalf("the purge whose first purge the drop lost reported %d purged, want 0", purged)
			}
			r.purged(t, keys)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newChunkLossRig(t, uri, row.bucket))
		})
	}
}

// markers stores a chunked record and deletes each of its chunks past the hold, and returns their
// keys, each of whose newest message is now a delete marker.
func (r *chunkLossRig) markers(t *testing.T) []string {
	t.Helper()
	keys := r.stored(t, "marked").Layout.Keys()
	for _, key := range keys {
		if err := r.raw.Delete(key); err != nil {
			t.Fatalf("delete the chunk %s: %v", key, err)
		}
	}
	return keys
}

// purged requires PurgeMarkers, made again once the connection is back, to purge every one of keys.
func (r *chunkLossRig) purged(t *testing.T, keys []string) {
	t.Helper()
	if purged, err := kvchunk.PurgeMarkers(r.ctx, r.kv, keys); err != nil || purged != len(keys) {
		t.Fatalf("the purge made again once the connection was back purged %d of %d markers (%v)", purged, len(keys), err)
	}
}
