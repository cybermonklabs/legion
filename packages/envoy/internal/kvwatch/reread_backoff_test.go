package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

var backoff = kvwatch.Backoff{First: 3 * time.Second, Max: 12 * time.Second}

func TestARereadThatMeetsItsConnectionClosedEndsTheWatcher(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, kv := clientBucket(t, uri)
	putKeys(t, kv, "one")
	handle := scripted(kv, stallsAfter(0))
	timers := &pending{}
	now := newClock()
	w := kvwatch.New("test cache", handle.handle(), newSeen(), answeredRewatch(t), kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatch.WithNow(now.Now), kvwatchtest.WithoutStreamProbe(),
		kvwatch.WithRereadBackoff(backoff))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read's scan idle wait", func() bool { return len(timers.idleWaits()) > 0 })
	idle := timers.lastIdle(t)
	now.advance(idle.delay)
	idle.fire()
	eventually(t, "the re-read of the timed-out scan to be armed", func() bool { return len(timers.armed(backoff.Wait(0))) > 0 })
	if w.NeedsRead() {
		t.Fatal("the watcher needs a read while its re-read is armed and its connection is open")
	}

	bustest.Close(t, client)
	if !w.NeedsRead() {
		t.Fatal("the retired watcher whose connection closed does not need a read; its re-read would only meet the closed connection")
	}
	timers.last(t, backoff.Wait(0)).fire()
	if err := w.Err(); err == nil || !strings.Contains(err.Error(), "connection closed") {
		t.Fatalf("once its re-read met its connection closed, the watcher's Err is %v, want its end", err)
	}
	if again := timers.armed(backoff.Wait(1)); len(again) != 0 {
		t.Fatalf("the re-read that met the closed connection was armed again (%d waits of %v)", len(again), backoff.Wait(1))
	}
	live, _ := bucket(t, uri)
	if err := w.Rewatch(context.Background(), live); err != nil {
		t.Fatalf("the Rewatch on a live connection: %v", err)
	}
	eventually(t, "the read on the live connection to complete", w.Following)
}

func TestABackoffWatchersFailedScheduledReadKeepsItsFollowingWatcher(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	into := newSeen()
	timers := &pending{}
	handle := scripted(kv, nil, fails(errors.New("the watch was refused")))
	w := kvwatch.New("test cache", handle.handle(), into, kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatchtest.WithoutStreamProbe(), kvwatch.WithScheduledRead(scheduledEvery), kvwatch.WithRereadBackoff(backoff))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)

	timers.last(t, scheduledEvery).fire()
	if got := handle.watches(); got != 2 {
		t.Fatalf("the handle was watched %d times, want the start's and the scheduled read's", got)
	}
	if retries := len(timers.armed(backoff.Wait(0))); retries != 1 {
		t.Fatalf("the failed scheduled read armed %d retries of %v, want one", retries, backoff.Wait(0))
	}
	putKeys(t, kv, "after-the-failed-setup")
	eventually(t, "the following watcher's delivery of a record written after the failed setup", func() bool {
		return into.has("after-the-failed-setup")
	})
	if !w.Following() || w.Err() != nil {
		t.Fatalf("after the scheduled read's setup failed: Following %v, Err %v; want following and no error", w.Following(), w.Err())
	}
}

func TestARereadBackoffDoublesToItsCapAndStartsAgainOnceAReadCompletes(t *testing.T) {
	t.Parallel()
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
	w := kvwatch.New("test cache", handle.handle(), into, kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithScanIdleAfterFunc(arm.idleFunc()),
		kvwatch.WithNow(now.Now), kvwatchtest.WithoutStreamProbe(),
		kvwatch.WithRereadBackoff(kvwatch.Backoff{First: 3 * time.Second, Max: 12 * time.Second}))
	t.Cleanup(w.Stop)
	idles := func() int {
		arm.mu.Lock()
		defer arm.mu.Unlock()
		return len(arm.idles)
	}
	timesOut := func(read, reread int) time.Duration {
		t.Helper()
		eventually(t, fmt.Sprintf("read %d's idle wait", read), func() bool { return idles() >= read })
		eventually(t, fmt.Sprintf("re-read %d to be armed", reread), func() bool {
			now.advance(kvwatch.BackoffScanIdleTimeout)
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
