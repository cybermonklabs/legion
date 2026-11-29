package kvwatch_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A watcher with a re-read backoff waits by it for each re-read of a scan that timed out: the
// first wait, doubled at each re-read up to the cap, and the first wait again once a read has
// completed. A watcher without one waits the fixed 5 s (TestATimedOutReadIsReadAgainByTheWatcher).
func TestARereadBackoffDoublesToItsCapAndStartsAgainOnceAReadCompletes(t *testing.T) {
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	if _, err := kv.Put("one", []byte("1")); err != nil {
		t.Fatalf("put: %v", err)
	}
	whole := func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		return kv.WatchAll(ctx)
	}
	handle := scripted(kv, stallsAfter(0), stallsAfter(0), stallsAfter(0), stallsAfter(0), whole, stallsAfter(0))
	into := newSeen()
	arm := &armed{}
	now := newClock()
	// No wait of the backoff is the scan idle timeout, which the fake AfterFunc tells idle waits by.
	w := kvwatch.New("test cache", handle.handle(), into, kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithNow(now.Now),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithRereadBackoff(kvwatch.Backoff{First: 3 * time.Second, Max: 12 * time.Second}))
	t.Cleanup(w.Stop)
	idles := func() int {
		arm.mu.Lock()
		defer arm.mu.Unlock()
		return len(arm.idles)
	}
	// timesOut ends the stalled scan of the read whose idle wait is the read-th armed, and answers
	// the wait of the re-read it arms, the reread-th.
	timesOut := func(read, reread int) time.Duration {
		t.Helper()
		eventually(t, fmt.Sprintf("read %d's idle wait", read), func() bool { return idles() >= read })
		eventually(t, fmt.Sprintf("re-read %d to be armed", reread), func() bool {
			now.advance(kvwatch.ScanIdleTimeout)
			arm.fireIdle(t)
			return arm.waits() == reread
		})
		return arm.asked()
	}

	w.Start()
	var waits []time.Duration
	for n := 1; n <= 4; n++ {
		waits = append(waits, timesOut(n, n))
		arm.fireIt(t)
	}
	eventually(t, "the fifth read's completion", w.Following)
	if err := kvwatch.WatchOn(w, handle.handle()); err != nil {
		t.Fatalf("the sixth read's watch: %v", err)
	}
	waits = append(waits, timesOut(6, 5))

	if want := []time.Duration{3 * time.Second, 6 * time.Second, 12 * time.Second, 12 * time.Second, 3 * time.Second}; !slices.Equal(waits, want) {
		t.Fatalf("the re-reads waited %v, want %v: doubling to the cap, and the first wait again after the read that completed", waits, want)
	}
	if got := handle.watches(); got != 6 {
		t.Fatalf("the handle was watched %d times, want 6", got)
	}
}
