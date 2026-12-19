package kvwatch_test

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A watcher given WithKeys reads and follows only the keys its pattern matches: its first read
// delivers those the bucket holds and no other, a later put of another key never reaches the
// cache, and the read names the stream it reads (Read.Stream), the bucket's creation time.
func TestAWatcherWithKeysReadsAndFollowsOnlyThoseKeys(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	for _, key := range []string{"watched.one", "other.one"} {
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	into := newSeen()
	w := kvwatch.New("test cache", kv, into, kvwatch.WithKeys("watched.*"))
	w.Start()
	t.Cleanup(w.Stop)
	if err := w.WaitComplete(testwait.Context(t)); err != nil {
		t.Fatalf("the first read did not complete: %v", err)
	}
	if !into.has("watched.one") || into.has("other.one") {
		t.Fatalf("after the first read the cache holds watched.one %v and other.one %v, want only watched.one", into.has("watched.one"), into.has("other.one"))
	}
	state, err := kv.ReadStreamState(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	if reads := into.reads(); len(reads) != 1 || !reads[0].Stream.Equal(state.Created) {
		t.Fatalf("reads begun %+v, want one naming the stream created at %s", reads, state.Created)
	}

	// other.two is stored before watched.two, and a watcher delivers in stream order, so a watcher
	// of every key would have handed it over by the time watched.two arrives.
	for _, key := range []string{"other.two", "watched.two"} {
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	eventually(t, "the later put of a watched key in the cache", func() bool { return into.has("watched.two") })
	if into.has("other.two") {
		t.Fatal("a put of a key the pattern does not match reached the cache")
	}
}

// A scan of every record hands its visit each key's last record, delete and purge markers
// included, with the key, the revision, the operation and the time the server stored it, and no
// value through a metadata-only watch. A scan of the live keys over the same bucket still hands
// the put alone, and both count one live key and two markers. An error the visit returns ends the
// scan with that error, as a live-key scan's does.
func TestScanExistingRecordsHandsEveryRecordMarkersIncluded(t *testing.T) {
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	lastSeq := func() uint64 {
		t.Helper()
		state, err := kv.ReadStreamState(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the bucket's stream: %v", err)
		}
		return state.LastSeq
	}
	put, err := kv.Put("put", []byte("value"))
	if err != nil {
		t.Fatalf("put put: %v", err)
	}
	if _, err := kv.Put("deleted", []byte("value")); err != nil {
		t.Fatalf("put deleted: %v", err)
	}
	if err := kv.Delete("deleted"); err != nil {
		t.Fatalf("delete deleted: %v", err)
	}
	deleted := lastSeq()
	if _, err := kv.Put("purged", []byte("value")); err != nil {
		t.Fatalf("put purged: %v", err)
	}
	if err := kv.Purge("purged"); err != nil {
		t.Fatalf("purge purged: %v", err)
	}
	purged := lastSeq()

	records := map[string]kvwatch.Entry{}
	scan, err := kvwatch.ScanExistingRecords(testwait.Context(t), kv, jetstream.AllKeys, "test records", kvwatch.ScanIdleTimeout, nil, slog.Default(), func(entry kvwatch.Entry) error {
		records[entry.Key] = entry
		return nil
	}, kvwatch.ScanMetaOnly())
	if err != nil {
		t.Fatalf("the scan of every record: %v", err)
	}
	want := map[string]struct {
		op       kvwatch.Op
		revision uint64
	}{"put": {kvwatch.OpPut, put}, "deleted": {kvwatch.OpDelete, deleted}, "purged": {kvwatch.OpPurge, purged}}
	if len(records) != len(want) {
		t.Fatalf("the scan of every record handed %v, want one record of each of %v", records, want)
	}
	for key, wanted := range want {
		got, ok := records[key]
		if !ok || got.Op != wanted.op || got.Revision != wanted.revision || got.Created.IsZero() || len(got.Value) != 0 {
			t.Fatalf("the scan of every record handed %s as %+v (held %v), want operation %d at revision %d with its stored time and no value",
				key, got, ok, wanted.op, wanted.revision)
		}
	}
	if scan != (kvwatch.KeyScan{Puts: 1, Markers: 2, Prefix: purged}) {
		t.Fatalf("the scan of every record counted %+v, want one live key, two markers and prefix %d", scan, purged)
	}

	var live []string
	liveScan, err := kvwatch.ScanExistingKeys(testwait.Context(t), kv, jetstream.AllKeys, "test keys", kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
		live = append(live, entry.Key)
		return nil
	}, kvwatch.ScanMetaOnly())
	if err != nil || len(live) != 1 || live[0] != "put" || liveScan.Puts != scan.Puts || liveScan.Markers != scan.Markers {
		t.Fatalf("the scan of the live keys handed %v and counted %+v (%v), want put alone and the same counts %+v", live, liveScan, err, scan)
	}

	stop := errors.New("the visit stops the scan")
	if _, err := kvwatch.ScanExistingRecords(testwait.Context(t), kv, jetstream.AllKeys, "test records", kvwatch.ScanIdleTimeout, nil, slog.Default(), func(kvwatch.Entry) error {
		return stop
	}); !errors.Is(err, stop) {
		t.Fatalf("a scan of every record whose visit failed returned %v, want the visit's error", err)
	}
}
