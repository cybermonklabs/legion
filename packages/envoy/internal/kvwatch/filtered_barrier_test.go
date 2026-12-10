package kvwatch_test

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// streamLastSeq is the last sequence of the stream of the bucket kv is a handle on.
func streamLastSeq(t *testing.T, kv bus.KeyValue) uint64 {
	t.Helper()
	state, err := kv.ReadStreamState(testContext(t))
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	return state.LastSeq
}

// A watcher of part of its bucket (kvwatch.WithKeys) completes its read past its barrier, which
// is a delete marker on bus.BarrierKey, a key its pattern does not match. The bucket holds keys
// outside the pattern too. Once the read's consumer is made, and before the read begins, another
// writer stores one watched key and one key outside the pattern, and every delivery after the
// scan's end is held (kvwatchtest.WindowWatch). The read stores its barrier after both; once the
// test lets the held deliveries through, the read completes past it (a read that instead logs
// that it could not read its bucket past its barrier, as one whose consumer never delivers that
// barrier does once its bound has passed, fails the row there, naming that line). The copy then
// holds the watched key written in the window and no key outside the pattern, and no record the
// copy was handed is the barrier's. Each key list the read asked the copy about (Cache.Unmarked)
// names watched keys alone, the window's among them. Every wait ends on its fact, bounded by the
// test binary's deadline alone.
func TestAFilteredWatchsReadCompletesPastItsBarrier(t *testing.T) {
	const pattern, watchedPrefix = "watched.*", "watched."
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	_, other := bucket(t, uri)
	putKeys(t, kv, "watched.one", "other.one")
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	into := newRecording()
	records := &logtest.Recorder{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), into,
		kvwatch.WithKeys(pattern), kvwatch.WithStreamProbeInterval(0), kvwatch.WithLogger(slog.New(records)))
	t.Cleanup(w.Stop)
	t.Cleanup(window.LetThrough)
	w.Start()

	wait(t, window.Made(), "the read's consumer to be made")
	putKeys(t, other, "watched.two", "other.two")
	written := streamLastSeq(t, kv)
	if into.has("watched.two") || len(into.reads()) != 0 {
		t.Fatalf("the copy holds watched.two (%v) or began a read (%d) before the read began: the order this row forces did not hold",
			into.has("watched.two"), len(into.reads()))
	}
	window.Release()

	eventually(t, "the read to store its barrier after the window's writes", func() bool {
		kvwatchtest.RequireNoSettleFailure(t, records, "the read")
		return streamLastSeq(t, kv) > written
	})
	window.LetThrough()
	eventually(t, "the read to complete past its barrier", func() bool {
		kvwatchtest.RequireNoSettleFailure(t, records, "the read")
		return w.Following()
	})
	for _, key := range []string{"watched.one", "watched.two"} {
		if !into.has(key) {
			t.Fatalf("the copy holds %v once its read completed, want %s, a watched key the bucket holds", into.keyList(), key)
		}
	}
	for _, key := range []string{"other.one", "other.two", bus.BarrierKey} {
		if into.has(key) || len(into.appliedOf(key)) != 0 {
			t.Fatalf("the copy was handed %+v of %s, which the watcher's pattern %s does not match, and holds %v", into.appliedOf(key), key, pattern, into.keyList())
		}
	}
	lists := into.askedLists()
	listedWindowKey := false
	for _, listed := range lists {
		for _, key := range listed {
			if rest, ok := strings.CutPrefix(key, watchedPrefix); !ok || strings.Contains(rest, ".") {
				t.Fatalf("the read asked the copy about the stored keys %v, which name %s, a key outside the watcher's pattern %s", listed, key, pattern)
			}
			listedWindowKey = listedWindowKey || key == "watched.two"
		}
	}
	if !listedWindowKey {
		t.Fatalf("the read asked the copy about the stored keys %v, none naming watched.two, which the bucket holds", lists)
	}
}
