package kvwatch_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

type earlyEndingWatches struct {
	jetstream.KeyValue
	before    func(watch int)
	delivered []int
	made      int
}

type earlyEndingWatch struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w earlyEndingWatch) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func (kv *earlyEndingWatches) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watch := kv.made
	kv.made++
	kv.before(watch)
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil || watch >= len(kv.delivered) {
		return watcher, err
	}
	var held []jetstream.KeyValueEntry
	for entry := range watcher.Updates() {
		if entry == nil {
			break
		}
		held = append(held, entry)
	}
	updates := make(chan jetstream.KeyValueEntry, len(held)+1)
	for _, entry := range slices.Insert(held, kv.delivered[watch], nil) {
		updates <- entry
	}
	close(updates)
	return earlyEndingWatch{KeyWatcher: watcher, updates: updates}, nil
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
			watches := &earlyEndingWatches{KeyValue: kv.WatchHandle(), delivered: row.delivered, before: func(watch int) {
				if watch == 1 {
					put(row.between)
				}
			}}
			var got []string
			scan, err := kvwatch.ScanWritesSince(ctx, bus.NewKeyValue(kv.Legacy(), watches, kv.Streams()), jetstream.AllKeys, "read writes", 1, kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
				got = append(got, entry.Key)
				return nil
			})
			if err != nil || !slices.Equal(got, row.want) || scan.Puts != len(row.want) {
				t.Fatalf("the scan handed over %v, counted %+v (%v), want %v", got, scan, err, row.want)
			}
			if watches.made != len(row.delivered)+1 {
				t.Fatalf("the scan made %d watches, want %d: one past each that ended early", watches.made, len(row.delivered)+1)
			}
		})
	}
}
