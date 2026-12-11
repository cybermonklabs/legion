package kvwatch_test

import (
	"testing"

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
