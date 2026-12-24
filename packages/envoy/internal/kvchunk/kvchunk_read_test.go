package kvchunk_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// sendCount counts the sends a counting handle makes.
type sendCount struct{ count atomic.Int64 }

func (c *sendCount) Inc(...[2]string) { c.count.Add(1) }

// Write, Delete and Collect given no series of their own (a nil sent) count each send on the
// series of the counting handle they are handed (bus.KeyValue.CountingSends), as every other write
// through that handle counts: a nil sent adds no series, and never takes the handle's away. A
// chunked Write sends each of its chunks and its head, and Delete and Collect send one delete for
// each chunk they are handed, so the handle's series counts each. The same calls on the bare handle
// given that series as their sent count the same: the control that the counts are the calls' own.
func TestAChunkCallGivenNoSeriesCountsOnTheHandlesOwn(t *testing.T) {
	conn := kvchunktest.SmallPayloadNATS(t)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: "kvchunk_counted_handle", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	record := []byte(`{"topics":["` + strings.Repeat("x", 3*kvchunktest.MaxPayload) + `"]}`)
	write := func(t *testing.T, handle bus.KeyValue, key string, sent kvchunk.Sent) kvchunk.Written {
		t.Helper()
		written, err := kvchunk.Write(t.Context(), handle, key, record, nil, kvchunk.Layout{}, func(ctx context.Context, kv bus.KeyValue, head []byte) (uint64, error) {
			return kv.PutWithin(ctx, key, head)
		}, stillClock(), slog.Default(), "record", sent)
		if err != nil || !written.Stored || !written.Layout.Chunked() {
			t.Fatalf("write %s: %+v (%v), want a chunked record stored", key, written, err)
		}
		return written
	}
	for _, row := range []struct {
		name   string
		onSent bool
	}{
		{"a nil sent on a counting handle", false},
		{"the series as sent on the bare handle", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			series := &sendCount{}
			handle, sent := kv.CountingSends(series), kvchunk.Sent(nil)
			prefix := "counted.handle."
			if row.onSent {
				handle, sent = kv, series
				prefix = "counted.sent."
			}
			written := write(t, handle, prefix+"written", sent)
			if want := int64(len(written.Layout.Keys()) + 1); series.count.Load() != want {
				t.Fatalf("a Write of %d chunks and its head counted %d sends, want %d", len(written.Layout.Keys()), series.count.Load(), want)
			}
			deleted := write(t, kv, prefix+"deleted", nil).Layout.Keys()
			before := series.count.Load()
			kvchunk.Delete(t.Context(), handle, deleted, slog.Default(), "record", prefix+"deleted", sent)
			if got := series.count.Load() - before; got != int64(len(deleted)) {
				t.Fatalf("a Delete of %d chunks counted %d sends, want %d", len(deleted), got, len(deleted))
			}
			collected := write(t, kv, prefix+"collected", nil).Layout.Keys()
			before = series.count.Load()
			if n, err := kvchunk.Collect(t.Context(), handle, collected, sent); err != nil || n != len(collected) {
				t.Fatalf("Collect of %d chunks collected %d (%v), want all", len(collected), n, err)
			}
			if got := series.count.Load() - before; got != int64(len(collected)) {
				t.Fatalf("a Collect of %d chunks counted %d sends, want %d", len(collected), got, len(collected))
			}
		})
	}
}

// stillClock is a clock that reads the instant it was made at every call: a test's write reads no
// time of its own, so kvchunk.WriteBound, read off the clock it is handed, cannot end a write a
// loaded machine paused between its chunks and its head.
func stillClock() func() time.Time {
	at := time.Now()
	return func() time.Time { return at }
}

// A damaged chunked record is answered with no layout, so no store deletes the chunks its manifest
// names: they were never proved to be its own, and a manifest any writer of the bucket can store
// may name another record's. Read answers it so on every damage it can meet - a chunk missing at
// the manifest's own revision, and chunks that join into another record than the manifest names -
// and a record it reads whole is the control, answered with its layout.
func TestReadAnswersADamagedRecordWithNoLayout(t *testing.T) {
	conn := kvchunktest.SmallPayloadNATS(t)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: "kvchunk_read", Storage: nats.MemoryStorage})
	kv, err := bus.OpenKeyValueAtStart(t.Context(), conn, js, "kvchunk_read")
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	record := []byte(`{"topics":["` + strings.Repeat("x", 3*kvchunktest.MaxPayload) + `"]}`)
	write := func(key string) kvchunk.Written {
		t.Helper()
		written, err := kvchunk.Write(t.Context(), kv, key, record, nil, kvchunk.Layout{}, func(_ context.Context, kv bus.KeyValue, head []byte) (uint64, error) {
			return kv.Put(key, head)
		}, stillClock(), slog.Default(), "record", nil)
		if err != nil || !written.Stored || !written.Layout.Chunked() {
			t.Fatalf("write %s: %+v (%v), want a chunked record stored", key, written, err)
		}
		return written
	}
	read := func(key string) ([]byte, kvchunk.Layout, error) {
		t.Helper()
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		value, layout, _, err := kvchunk.Read(context.Background(), kv, key, entry.Value(), entry.Revision())
		return value, layout, err
	}

	whole := write("whole")
	value, layout, err := read("whole")
	if err != nil || !slices.Equal(value, record) || layout != whole.Layout {
		t.Fatalf("a whole chunked record reads %d bytes with layout %+v (%v), want the record and %+v", len(value), layout, err, whole.Layout)
	}

	missing := write("missing")
	if err := kv.Delete(missing.Layout.Keys()[1]); err != nil {
		t.Fatalf("delete a chunk: %v", err)
	}
	changed := write("changed")
	chunk, err := kv.Get(changed.Layout.Keys()[0])
	if err != nil {
		t.Fatalf("read a chunk: %v", err)
	}
	altered := slices.Clone(chunk.Value())
	altered[0] ^= 1
	if _, err := kv.Put(changed.Layout.Keys()[0], altered); err != nil {
		t.Fatalf("rewrite a chunk: %v", err)
	}
	for _, key := range []string{"missing", "changed"} {
		if _, layout, err := read(key); !errors.Is(err, kvchunk.ErrDamaged) || layout != (kvchunk.Layout{}) {
			t.Fatalf("a record with a %s chunk reads layout %+v (%v), want no layout and ErrDamaged", key, layout, err)
		}
	}
}

// A read that holds a manifest whose chunks a rewrite deleted since reads the key again and answers
// the record that replaced it, whole, rather than a damaged record: the read of the old manifest's
// chunks meets a missing chunk, finds the key at a new revision, and reads that. The control is the
// same old manifest after the key is deleted, which is answered as no record at all.
func TestReadOfAManifestARewriteReplacedAnswersTheNewRecord(t *testing.T) {
	conn := kvchunktest.SmallPayloadNATS(t)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: "kvchunk_reread", Storage: nats.MemoryStorage})
	kv, err := bus.OpenKeyValueAtStart(t.Context(), conn, js, "kvchunk_reread")
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	write := func(record []byte, replaced kvchunk.Layout) kvchunk.Written {
		t.Helper()
		written, err := kvchunk.Write(t.Context(), kv, "rewritten", record, nil, replaced, func(_ context.Context, kv bus.KeyValue, head []byte) (uint64, error) {
			return kv.Put("rewritten", head)
		}, stillClock(), slog.Default(), "record", nil)
		if err != nil || !written.Stored || !written.Layout.Chunked() {
			t.Fatalf("write the record: %+v (%v), want a chunked record stored", written, err)
		}
		return written
	}
	first := []byte(`{"topics":["` + strings.Repeat("a", 3*kvchunktest.MaxPayload) + `"]}`)
	second := []byte(`{"topics":["` + strings.Repeat("b", 3*kvchunktest.MaxPayload) + `"]}`)
	old := write(first, kvchunk.Layout{})
	stale, err := kv.Get("rewritten")
	if err != nil {
		t.Fatalf("read the first manifest: %v", err)
	}
	replacing := write(second, old.Layout)
	if _, err := kv.Get(old.Layout.Keys()[0]); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the rewrite left the first record's chunk (%v), so the read meets no missing chunk", err)
	}
	value, layout, revision, err := kvchunk.Read(context.Background(), kv, "rewritten", stale.Value(), stale.Revision())
	if err != nil || !slices.Equal(value, second) || layout != replacing.Layout || revision != replacing.Revision {
		t.Fatalf("a read of the replaced manifest answered %d bytes at revision %d with layout %+v (%v), want the second record at %d",
			len(value), revision, layout, err, replacing.Revision)
	}
	if err := kv.Delete("rewritten"); err != nil {
		t.Fatalf("delete the key: %v", err)
	}
	if _, _, _, err := kvchunk.Read(context.Background(), kv, "rewritten", stale.Value(), stale.Revision()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a read of the replaced manifest after the key's delete answered %v, want nats.ErrKeyNotFound", err)
	}
}
