package kvwatch_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAScanOfTheWritesSinceARevisionHandsOverEachPutFromIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	ctx := testwait.Context(t)

	js := jetStream(t, conn)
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

// TestAScanOfTheWritesSinceARevisionGoesOnPastEachWatchThatEndsEarly: a watch made while a write
// replaces a message delivers its end marker before that write. The scan hands over each key's
// newest put once, also where the next watch ends early too and another key was written between
// the two.
func TestAScanOfTheWritesSinceARevisionGoesOnPastEachWatchThatEndsEarly(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		puts      []string
		delivered []int
		between   []string
		want      []string
	}{
		{"in the middle", []string{"a", "b", "c"}, []int{1}, nil, []string{"a", "b", "c"}},
		{"before its first write", []string{"a"}, []int{0}, nil, []string{"a"}},
		{"before each of two writes", []string{"a", "b"}, []int{0, 1, 0}, nil, []string{"a", "b"}},
		{"twice in a row, with a write between", []string{"a"}, []int{0, 1}, []string{"b", "a"}, []string{"b", "a"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, kv := bucket(t, testnats.URL(t))
			ctx := testwait.Context(t)
			put := func(keys []string) {
				for _, key := range keys {
					if _, err := kv.WatchHandle().Put(ctx, key, []byte("written")); err != nil {
						t.Fatalf("put %s: %v", key, err)
					}
				}
			}
			put(row.puts)
			watches := &kvwatchtest.EarlyWatches{KeyValue: kv.WatchHandle(), Before: func(watch int) {
				if watch == 1 {
					put(row.between)
				}
			}}
			watches.End(row.delivered...)
			var got []string
			scan, err := kvwatch.ScanWritesSince(ctx, bus.NewKeyValue(kv.Legacy(), watches, kv.Streams()), jetstream.AllKeys, "read writes", 1, kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
				got = append(got, entry.Key)
				return nil
			})
			if err != nil || !slices.Equal(got, row.want) || scan.Puts != len(row.want) {
				t.Fatalf("the scan handed over %v, counted %+v (%v), want %v", got, scan, err, row.want)
			}
			if made := watches.Made(); made != len(row.delivered)+1 {
				t.Fatalf("the scan made %d watches, want %d: one past each that ended early", made, len(row.delivered)+1)
			}
		})
	}
}

// TestAScanOfTheWritesSinceARevisionEndsWhereNoWatchDeliversAWrite: the leader names a write that a
// watch does not deliver, as it does where it cannot open the block that holds the write.
func TestAScanOfTheWritesSinceARevisionEndsWhereNoWatchDeliversAWrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		delivered []int
		again     int
		want      []string
		watches   int
	}{
		{name: "from the first watch on", delivered: []int{0, 0, 0, 0, 0}, watches: 2},
		{name: "past a delivered write", delivered: []int{1, 0, 0, 0, 0}, want: []string{"a"}, watches: 3},
		{name: "with a newer write between two watches", delivered: []int{0, 0, 0, 0, 0}, again: 1, watches: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, kv := bucket(t, testnats.URL(t))
			ctx := testwait.Context(t)
			put := func(key string) {
				if _, err := kv.WatchHandle().Put(ctx, key, []byte("written")); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}
			put("a")
			put("b")
			watches := &kvwatchtest.EarlyWatches{KeyValue: kv.WatchHandle(), Before: func(watch int) {
				if row.again != 0 && watch == row.again {
					put("b")
				}
			}}
			watches.End(row.delivered...)
			var got []string
			scan, err := kvwatch.ScanWritesSince(ctx, bus.NewKeyValue(kv.Legacy(), watches, kv.Streams()), jetstream.AllKeys, "read writes", 1, kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
				got = append(got, entry.Key)
				return nil
			})
			if !errors.Is(err, bus.ErrUnreadableSubject) || scan != (kvwatch.KeyScan{}) || !slices.Equal(got, row.want) {
				t.Fatalf("a scan whose watches leave a write out handed over %v and answered %+v (%v), want %v, no count and bus.ErrUnreadableSubject", got, scan, err, row.want)
			}
			if made := watches.Made(); made != row.watches {
				t.Fatalf("the scan made %d watches, want %d: it ends once two in a row deliver nothing beside one newest write", made, row.watches)
			}
		})
	}
}

// TestAScanOfTheWritesSinceARevisionEndsWhereTheNewestWriteIsNotRead: the leader finds no message under
// the keys where it cannot open the block of the newest one, the answer it also gives for a bucket that
// holds none of them.
func TestAScanOfTheWritesSinceARevisionEndsWhereTheNewestWriteIsNotRead(t *testing.T) {
	t.Parallel()
	const keys = "asked.*"
	for _, row := range []struct {
		name    string
		written []string
		missed  int
		want    []string
		wantErr error
	}{
		{name: "never read", written: []string{"asked.a", "other"}, missed: -1, wantErr: bus.ErrUnreadableSubject},
		{name: "read at the second try", written: []string{"asked.a", "other"}, missed: 1, want: []string{"asked.a"}},
		{name: "no such key", written: []string{"other"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			_, held := bucket(t, url)
			ctx := testwait.Context(t)
			for _, key := range row.written {
				if _, err := held.WatchHandle().Put(ctx, key, []byte("written")); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}
			unread := kvwatchtest.StartUnreadKeys(t, url, testBucketName)
			relayed := testnats.Connect(t, unread.URL())
			t.Cleanup(relayed.Close)
			kv, err := bus.OpenKeyValue(ctx, relayed, jetStream(t, relayed), testBucketName)
			if err != nil {
				t.Fatalf("open the bucket through the relay: %v", err)
			}
			unread.Miss(keys, row.missed)
			watches := &kvwatchtest.EarlyWatches{KeyValue: kv.WatchHandle()}
			if len(row.written) > 1 {
				watches.End(0)
			}
			var got []string
			_, err = kvwatch.ScanWritesSince(ctx, bus.NewKeyValue(kv.Legacy(), watches, kv.Streams()), keys, "read writes", 1, kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
				got = append(got, entry.Key)
				return nil
			})
			if !errors.Is(err, row.wantErr) || !slices.Equal(got, row.want) {
				t.Fatalf("the scan handed over %v (%v), want %v and %v", got, err, row.want, row.wantErr)
			}
		})
	}
}

type watchesFromTheFirstRevision struct{ jetstream.KeyValue }

func (w watchesFromTheFirstRevision) Watch(ctx context.Context, keys string, _ ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return w.KeyValue.Watch(ctx, keys)
}

// TestAScanOfTheWritesSinceARevisionHandsOverNoOlderWrite: a watch that the client restarts before its
// first delivery begins at the bucket's first revision again, whatever revision it was made from.
func TestAScanOfTheWritesSinceARevisionHandsOverNoOlderWrite(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	ctx := testwait.Context(t)
	var from uint64
	for _, key := range []string{"a", "b", "c"} {
		revision, err := kv.WatchHandle().Put(ctx, key, []byte("written"))
		if err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		if key == "b" {
			from = revision
		}
	}
	var got []string
	scan, err := kvwatch.ScanWritesSince(ctx, bus.NewKeyValue(kv.Legacy(), watchesFromTheFirstRevision{kv.WatchHandle()}, kv.Streams()), jetstream.AllKeys, "read writes", from, kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
		got = append(got, entry.Key)
		return nil
	})
	if want := []string{"b", "c"}; err != nil || !slices.Equal(got, want) || scan.Puts != len(want) {
		t.Fatalf("a scan from revision %d handed over %v and counted %+v (%v), want %v", from, got, scan, err, want)
	}
}

func TestAScanOfTheWritesSinceARevisionFailsWhereTheNewestRevisionIsNotRead(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	ctx := testwait.Context(t)
	if _, err := kv.WatchHandle().Put(ctx, "a", []byte("written")); err != nil {
		t.Fatalf("put a: %v", err)
	}
	unread := bus.NewKeyValue(kvwatchtest.ClosedLeaderReads(t, kv), kv.WatchHandle(), kv.Streams())
	scan, err := kvwatch.ScanWritesSince(ctx, unread, jetstream.AllKeys, "read writes", 1, kvwatch.ScanIdleTimeout, slog.Default(), func(kvwatch.Entry) error { return nil })
	if !errors.Is(err, natsgo.ErrConnectionClosed) || scan != (kvwatch.KeyScan{}) {
		t.Fatalf("a scan whose read of the newest revision fails = %+v (%v), want no count and nats.ErrConnectionClosed", scan, err)
	}
}
