package kvwatch_test

import (
	"log/slog"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read of the writes since a revision is not a key scan: it hands over each put from that
// revision on, in stream order, every write of a key written again since then, and no put before
// it, though the stream still holds those; a delete marker counts and is not handed over. A key
// scan of the same bucket would hand over only each live key's newest put: a3 and c1.
func TestAScanOfTheWritesSinceARevisionHandsOverEachPutFromIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	ctx := testwait.Context(t)

	// Keep all three writes to a; the bucket helper keeps only the latest write per key.
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, err := js.StreamInfo("KV_"+kv.Bucket(), natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	stream.Config.MaxMsgsPerSubject = 3
	if _, err := js.UpdateStream(&stream.Config, natsgo.Context(ctx)); err != nil {
		t.Fatalf("keep three writes per key: %v", err)
	}

	type write struct {
		key, value string
		revision   uint64
	}
	handle := kv.WatchHandle()
	put := func(key, value string) write {
		t.Helper()
		revision, err := handle.Put(ctx, key, []byte(value))
		if err != nil {
			t.Fatalf("put %s=%s: %v", key, value, err)
		}
		return write{key, value, revision}
	}
	put("a", "a1")
	from := put("b", "b1").revision + 1
	want := []write{put("a", "a2"), put("c", "c1"), put("a", "a3")}
	if err := handle.Delete(ctx, "b"); err != nil {
		t.Fatalf("delete b: %v", err)
	}

	var got []write
	scan, err := kvwatch.ScanWritesSince(ctx, kv, jetstream.AllKeys, "read writes", from, kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
		got = append(got, write{entry.Key, string(entry.Value), entry.Revision})
		return nil
	})
	if err != nil {
		t.Fatalf("read writes from revision %d: %v", from, err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("writes from revision %d = %+v, want %+v in stream order", from, got, want)
	}
	if scan.Puts != 3 || scan.Markers != 1 {
		t.Errorf("scan counted %+v, want 3 puts and 1 marker", scan)
	}
}

// nats.go reads ResumeFromRevision(0) as no start revision and delivers each key's newest message,
// so a read from revision 0 is refused before it makes a watch.
func TestAScanOfTheWritesSinceARevisionRefusesRevisionZero(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	const what = "read writes"
	_, err := kvwatch.ScanWritesSince(testwait.Context(t), kv, jetstream.AllKeys, what, 0, kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
		t.Fatalf("scan from revision zero handed over %+v", entry)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), what) {
		t.Fatalf("scan from revision zero returned %v, want an error naming %q", err, what)
	}
}
