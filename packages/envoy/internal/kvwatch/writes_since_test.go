package kvwatch_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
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

// TestAScanOfTheWritesSinceARevisionGoesOnPastWhatItsWatchesLeaveOut: a watch made while a write
// replaces a message delivers its end marker before that write. A leader that cannot open the block of
// a message lists its key, delivers it to no watch and finds no message there or in any later block when
// it is asked for the first one from a revision in that block on. The scan hands over each other put
// once, also where a key is written again between two watches.
func TestAScanOfTheWritesSinceARevisionGoesOnPastWhatItsWatchesLeaveOut(t *testing.T) {
	t.Parallel()
	const keys = "asked.*"
	for _, row := range []struct {
		name       string
		puts       []string
		unread     [][2]uint64
		newest     bool
		delivered  []int
		between    []string
		stall      bool
		want       []string
		wantUnread []string
		watches    int
	}{
		{name: "no such key", puts: []string{"other"}},
		{name: "a watch that ends in the middle", puts: []string{"asked.a", "asked.b", "asked.c"}, delivered: []int{1}, want: []string{"asked.a", "asked.b", "asked.c"}, watches: 2},
		{name: "a watch that ends before each write", puts: []string{"asked.a", "asked.b"}, delivered: []int{0, 0, 0}, want: []string{"asked.a", "asked.b"}, watches: 2},
		{name: "two such watches with a write between", puts: []string{"asked.a", "asked.c"}, delivered: []int{0, 0}, between: []string{"asked.b", "asked.c"}, want: []string{"asked.a", "asked.b", "asked.c"}, watches: 3},
		{name: "the first write", puts: []string{"asked.a", "asked.b"}, unread: [][2]uint64{{1, 1}}, delivered: []int{0}, want: []string{"asked.b"}, wantUnread: []string{"1 to 1"}, watches: 1},
		{name: "two writes in the middle", puts: []string{"asked.a", "asked.b", "asked.c", "asked.d"}, unread: [][2]uint64{{2, 3}}, delivered: []int{1, 0}, want: []string{"asked.a", "asked.d"}, wantUnread: []string{"2 to 3"}, watches: 2},
		{name: "writes behind a watch that stalls", puts: []string{"asked.a", "asked.b", "asked.c"}, unread: [][2]uint64{{2, 2}}, delivered: []int{1}, stall: true, want: []string{"asked.a", "asked.c"}, wantUnread: []string{"2 to 2"}, watches: 1},
		{name: "nine writes in the middle", puts: []string{"asked.a", "asked.b", "asked.c", "asked.d", "asked.e", "asked.f", "asked.g", "asked.h", "asked.i", "asked.j", "asked.k", "asked.l"}, unread: [][2]uint64{{2, 10}}, delivered: []int{1, 0}, want: []string{"asked.a", "asked.k", "asked.l"}, wantUnread: []string{"2 to 10"}, watches: 3},
		{name: "two parts", puts: []string{"asked.a", "asked.b", "asked.c", "asked.d", "asked.e"}, unread: [][2]uint64{{2, 2}, {4, 4}}, delivered: []int{1, 0, 0}, want: []string{"asked.a", "asked.c", "asked.e"}, wantUnread: []string{"2 to 2", "4 to 4"}, watches: 3},
		{name: "the newest write", puts: []string{"asked.a", "asked.b"}, unread: [][2]uint64{{2, 2}}, newest: true, delivered: []int{1}, want: []string{"asked.a"}, wantUnread: []string{"2 to 2"}, watches: 1},
		{name: "each write", puts: []string{"asked.a", "asked.b"}, unread: [][2]uint64{{1, 2}}, newest: true, delivered: []int{0}, wantUnread: []string{"1 to 2"}, watches: 1},
		{name: "the newest write under another key's", puts: []string{"asked.a", "asked.b", "other"}, unread: [][2]uint64{{2, 2}}, newest: true, delivered: []int{1}, want: []string{"asked.a"}, wantUnread: []string{"2 to 3"}, watches: 1},
		{name: "the newest write, which the watch delivered", puts: []string{"asked.a", "asked.b"}, newest: true, want: []string{"asked.a", "asked.b"}, watches: 1},
		{name: "each write, with a newer one at the next watch", puts: []string{"asked.a"}, unread: [][2]uint64{{1, 3}}, delivered: []int{0, 0, 0, 0}, between: []string{"asked.b"}, wantUnread: []string{"1 to 2"}, watches: 2},
		{name: "a write read as the newest alone", puts: []string{"asked.a"}, unread: [][2]uint64{{1, 1}}, delivered: []int{0, 0, 0, 0}, wantUnread: []string{"1 to 1"}, watches: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			_, held := bucket(t, url)
			ctx := testwait.Context(t)
			put := func(keys []string) {
				for _, key := range keys {
					if _, err := held.WatchHandle().Put(ctx, key, []byte("written")); err != nil {
						t.Fatalf("put %s: %v", key, err)
					}
				}
			}
			put(row.puts)
			unread := bustest.StartUnreadableKeys(t, url, testBucketName)
			unread.FailWhere(func(read bustest.StoredRead) bool {
				if read.Kind == bustest.LastRead {
					return row.newest
				}
				return slices.ContainsFunc(row.unread, func(part [2]uint64) bool { return part[0] <= read.Seq && read.Seq <= part[1] })
			})
			relayed := testnats.Connect(t, unread.URL())
			t.Cleanup(relayed.Close)
			kv, err := bus.OpenKeyValue(ctx, relayed, jetStream(t, relayed), testBucketName)
			if err != nil {
				t.Fatalf("open the bucket through the relay: %v", err)
			}
			watches := &kvwatchtest.EarlyWatches{KeyValue: kv.WatchHandle(), Stall: row.stall, Before: func(watch int) {
				if watch == 1 {
					put(row.between)
				}
			}}
			watches.End(row.delivered...)
			idle := kvwatch.ScanIdleTimeout
			if row.stall {
				idle = time.Second
			}
			var got []string
			scan, err := kvwatch.ScanWritesSince(ctx, bus.NewKeyValue(kv.Legacy(), watches, kv.Streams()), keys, "read writes", 1, idle, slog.Default(), func(entry kvwatch.Entry) error {
				got = append(got, entry.Key)
				return nil
			})
			if !slices.Equal(got, row.want) || scan.Puts != len(row.want) || errors.Is(err, bus.ErrUnreadableSubject) != (len(row.wantUnread) != 0) || (err != nil && len(row.wantUnread) == 0) {
				t.Fatalf("the scan handed over %v and counted %+v (%v), want %v and the unread revisions %q", got, scan, err, row.want, row.wantUnread)
			}
			if made := watches.Made(); made != row.watches {
				t.Errorf("the scan made %d watches, want %d", made, row.watches)
			}
			for _, part := range row.wantUnread {
				if !strings.Contains(err.Error(), "revisions "+part+":") {
					t.Fatalf("the scan's error is %v, want it to name the revisions %s", err, part)
				}
			}
		})
	}
}

// TestAScanOfTheWritesSinceARevisionEndsBesideWritesThatNeverPause: each entry that the scan hands
// over writes another, so the leader always holds a newer one. The scan makes three more watches past
// the newest write at its start, and says that it ended behind the leader. One from the revision after
// its last hands over the rest.
// So it does where the leader cannot read that newest write, and the scan takes the one behind it from the
// leader: the first entry handed over writes two.
func TestAScanOfTheWritesSinceARevisionEndsBesideWritesThatNeverPause(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		unread    uint64
		delivered []int
		first     []string
		want      []string
		watches   int
	}{
		{"each write read", 0, nil, nil, []string{"a", "b", "late", "late", "late"}, 4},
		{"the newest write at the start not read", 2, []int{1, 0}, []string{"later"}, []string{"a", "late", "later", "late", "late", "late"}, 5},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			_, held := bucket(t, url)
			unread := bustest.StartUnreadableKeys(t, url, testBucketName)
			unread.FailWhere(func(read bustest.StoredRead) bool { return read.Kind != bustest.LastRead && read.Seq == row.unread })
			relayed := testnats.Connect(t, unread.URL())
			t.Cleanup(relayed.Close)
			opened, err := bus.OpenKeyValue(testwait.Context(t), relayed, jetStream(t, relayed), testBucketName)
			if err != nil {
				t.Fatalf("open the bucket through the relay: %v", err)
			}
			watches := &kvwatchtest.EarlyWatches{KeyValue: opened.WatchHandle()}
			watches.End(row.delivered...)
			kv := bus.NewKeyValue(opened.Legacy(), watches, opened.Streams())
			made := scanBesideWritesThatNeverPause(t, held, kv, watches, row.unread != 0, row.first, row.want)
			if made != row.watches {
				t.Errorf("the scan made %d watches, want %d", made, row.watches)
			}
		})
	}
}

func scanBesideWritesThatNeverPause(t *testing.T, held, kv bus.KeyValue, watches *kvwatchtest.EarlyWatches, wantUnread bool, first, want []string) (made int) {
	t.Helper()
	ctx := testwait.Context(t)
	put := func(key string) {
		if _, err := held.WatchHandle().Put(ctx, key, []byte("written")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	put("a")
	put("b")
	const enough = 20
	var last uint64
	scan := func(from uint64, unread bool, visit func()) []string {
		var got []string
		scanned, err := kvwatch.ScanWritesSince(ctx, kv, jetstream.AllKeys, "read writes", from, kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
			if got = append(got, entry.Key); len(got) == enough {
				return errors.New("the scan does not end")
			}
			last = entry.Revision
			visit()
			return nil
		})
		if errors.Is(err, bus.ErrUnreadableSubject) != unread || (err != nil && !unread) {
			t.Fatalf("scan from revision %d: %v, after %v, want a write not read: %t", from, err, got, unread)
		}
		if behind := from == 1; scanned.Behind != behind || scanned.Last != last {
			t.Fatalf("scan from revision %d = %+v, want it behind the leader: %t, and its last write at %d", from, scanned, behind, last)
		}
		return got
	}
	if got := scan(1, wantUnread, func() {
		put("late")
		for _, key := range first {
			put(key)
		}
		first = nil
	}); !slices.Equal(got, want) {
		t.Fatalf("a scan beside writes that never pause handed over %v, want %v", got, want)
	}
	made = watches.Made()
	if got, want := scan(last+1, false, func() {}), []string{"late"}; !slices.Equal(got, want) {
		t.Fatalf("the next scan handed over %v, want %v", got, want)
	}
	return made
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
	if !errors.Is(err, natsgo.ErrConnectionClosed) || scan != (kvwatch.WritesScan{}) {
		t.Fatalf("a scan whose read of the newest revision fails = %+v (%v), want no count and nats.ErrConnectionClosed", scan, err)
	}
}

// TestAScanWhoseNewestWriteIsUnreadRefusesACopyThatDoesNotLead: the leader cannot open the block of the
// newest write, and a copy that is not the leader answers how far the stream goes. That copy can be
// behind, so its answer ends no scan.
func TestAScanWhoseNewestWriteIsUnreadRefusesACopyThatDoesNotLead(t *testing.T) {
	t.Parallel()
	for _, answered := range notLeaderAnswers {
		t.Run(answered.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			_, held := bucket(t, url)
			putKeys(t, held, "a")
			unread := bustest.StartUnreadableKeys(t, url, testBucketName)
			unread.FailWhere(func(bustest.StoredRead) bool { return true })
			relayed := testnats.Connect(t, unread.URL())
			t.Cleanup(relayed.Close)
			ctx := testwait.Context(t)
			kv, err := bus.OpenKeyValue(ctx, relayed, jetStream(t, relayed), testBucketName)
			if err != nil {
				t.Fatalf("open the bucket through the relay: %v", err)
			}
			behind := bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), answeredBy{JetStream: kv.Streams(), cluster: answered.cluster})
			scan, err := kvwatch.ScanWritesSince(ctx, behind, jetstream.AllKeys, "read writes", 1, kvwatch.ScanIdleTimeout, slog.Default(), func(kvwatch.Entry) error { return nil })
			if !errors.Is(err, kvwatch.ErrNotFromLeader) || scan != (kvwatch.WritesScan{}) {
				t.Fatalf("a scan whose stream read another copy answered = %+v (%v), want no count and ErrNotFromLeader", scan, err)
			}
		})
	}
}
