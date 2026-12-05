package githubapp

import (
	"net/http"
	"testing"
)

// The kept answers are bounded by bytes: at the bound the cache drops the answer used least
// recently, and never holds more than the bound. Each answer here is padded to the same size, so a
// cache sized at two and a half answers holds two: after a, b and a again, c drops b, the one used
// least recently, though b was read after a.
func TestTheConditionalCacheDropsTheLeastRecentlyUsedAtItsBound(t *testing.T) {
	t.Parallel()
	const padding = 4096
	path := func(number string) string { return "/repos/acme/widgets/pulls/" + number }

	measure := NewConditionalReads(ConditionalReadsLimit)
	client, github := newETagGitHub(t, WithConditionalReads(measure))
	github.mu.Lock()
	github.padding = padding
	github.mu.Unlock()
	read(t, client, 1, path("1"))
	one := measure.KeptBytes()
	if one <= padding {
		t.Fatalf("one kept answer of more than %d bytes is charged %d bytes", padding, one)
	}

	bound := 2*one + one/2
	reads := NewConditionalReads(bound)
	client, github = newETagGitHub(t, WithConditionalReads(reads))
	github.mu.Lock()
	github.padding = padding
	github.mu.Unlock()
	sent := func(number string) bool {
		t.Helper()
		read(t, client, 1, path(number))
		if held := reads.KeptBytes(); held > bound {
			t.Fatalf("after a read of %s the cache holds %d bytes, past its bound of %d", path(number), held, bound)
		}
		seen := github.requests()
		last := seen[len(seen)-1]
		if last.ifNoneMatch != "" && last.status != http.StatusNotModified {
			t.Fatalf("the read of %s sent If-None-Match %q and was answered %d, want 304", path(number), last.ifNoneMatch, last.status)
		}
		return last.ifNoneMatch != ""
	}
	for _, number := range []string{"1", "2"} {
		if sent(number) {
			t.Fatalf("the first read of %s sent If-None-Match", path(number))
		}
	}
	if !sent("1") {
		t.Fatalf("the second read of %s sent no If-None-Match: its answer was not kept", path("1"))
	}
	if sent("3") {
		t.Fatalf("the first read of %s sent If-None-Match", path("3"))
	}
	if !sent("1") {
		t.Fatalf("a read of %s, the answer used most recently before %s, sent no If-None-Match: the cache dropped it", path("1"), path("3"))
	}
	if sent("2") {
		t.Fatalf("a read of %s, the answer used least recently, sent If-None-Match: the cache kept it past its bound", path("2"))
	}
}
