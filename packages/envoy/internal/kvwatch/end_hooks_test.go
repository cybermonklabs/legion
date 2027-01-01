//go:build testhooks

package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	envoyclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEndsWaitTakesAResultSentAsItsContextEnded(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for attempt := range 1000 {
		before := make(chan error, 1)
		before <- nil
		if _, taken := kvwatch.TakeWithinAfter(ended, before, nil); !taken {
			t.Fatalf("attempt %d: a result sent before the wait was not taken once its context had ended", attempt)
		}
		at := make(chan error, 1)
		if _, taken := kvwatch.TakeWithinAfter(ended, at, func() { at <- nil }); !taken {
			t.Fatalf("attempt %d: a result sent as the wait read its context as ended was not taken", attempt)
		}
	}
	if _, taken := kvwatch.TakeWithinAfter(ended, make(chan error, 1), nil); taken {
		t.Fatal("a wait whose context ended with no result said it had one")
	}
	closed := make(chan struct{})
	close(closed)
	if _, taken := kvwatch.TakeWithinAfter(ended, closed, nil); !taken {
		t.Fatal("a wait for a channel closed before its context ended said the channel was open")
	}
	live, stop := context.WithCancel(context.Background())
	defer stop()
	sent := make(chan error, 1)
	sent <- errors.New("the stop's own error")
	if err, taken := kvwatch.TakeWithinAfter(live, sent, nil); !taken || err == nil || err.Error() != "the stop's own error" {
		t.Fatalf("a wait under a live context read %v, %t; want the stop's own error", err, taken)
	}
}

func enteredCallbackWatcher(t *testing.T, options ...kvwatch.Option) (*kvwatch.Watcher, *atomic.Int32, func()) {
	t.Helper()
	_, kv := bucket(t, testnats.URL(t))
	for _, key := range []string{"first", "second"} {
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	entered, release := make(chan struct{}), make(chan struct{})
	releaseCallback := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseCallback)
	callbacks := new(atomic.Int32)
	w := kvwatch.New("test cache", kv, newSeen(), append(options, kvwatch.WithBeforeApply(func(kvwatch.Read) {
		if callbacks.Add(1) == 1 {
			close(entered)
			<-release
		}
	}))...)
	w.Start()
	testwait.Receive(t, "the first cache callback to begin", entered)
	return w, callbacks, releaseCallback
}

func TestEndWaitsForAnEnteredCacheCallbackAndStartsNoneAfterItsStop(t *testing.T) {
	t.Parallel()
	w, callbacks, releaseCallback := enteredCallbackWatcher(t)
	ids, ended := make(chan uint64, 1), make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		w.End(t.Context())
		close(ended)
	}()
	t.Cleanup(func() {
		releaseCallback()
		testwait.ReceiveInCleanup(t, "End after releasing its entered callback", ended)
	})
	ending := testwait.Receive(t, "End's goroutine to start", ids)
	eventually(t, "End to wait for the cache callback it found entered", func() bool {
		select {
		case <-ended:
			t.Fatal("End returned while the cache callback it found entered had not returned")
		default:
		}
		return parkedInEnd(ending)
	})
	releaseCallback()
	testwait.Receive(t, "End to return once the entered cache callback returned", ended)
	if got := callbacks.Load(); got != 1 {
		t.Fatalf("cache callbacks begun = %d, want only the one entered before End's stop", got)
	}
}

func TestEndWaitsPastItsDeadlineForAnEnteredCacheCallback(t *testing.T) {
	t.Parallel()
	logger, records := jsonLogger(t)
	w, callbacks, releaseCallback := enteredCallbackWatcher(t, kvwatch.WithLogger(logger), kvwatchtest.WithoutStreamProbe())
	ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
	defer cancel()
	ended := endPastItsDeadline(t, func() { w.End(ctx) }, "the cache callback it found entered")
	releaseCallback()
	testwait.Receive(t, "End to return once the entered cache callback returned", ended)
	want := strings.Join([]string{
		"ERROR test cache watcher end found a watch or its callback still running: context deadline exceeded",
		"ERROR test cache watcher end failed: delete its consumer: context deadline exceeded",
	}, ", ")
	if got := strings.Join(warnings(records()), ", "); got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
	if got := callbacks.Load(); got != 1 {
		t.Fatalf("cache callbacks begun = %d, want only the one entered before End's stop", got)
	}
}

func TestEndWithinReturnsAtItsDeadlineAfterItNamedWhatStillRuns(t *testing.T) {
	t.Parallel()
	const running = " test cache watcher end found a watch or its callback still running: "
	const passed = "ERROR test cache watcher end failed: delete its consumer: context deadline exceeded"
	lost := "WARN test cache watcher's consumer was left to the server: the connection was lost before its delete: " +
		bus.Reconnecting(fmt.Errorf("delete its consumer: %w", bus.ErrConnectionLost)).Error()
	for _, row := range []struct {
		name         string
		bounded      func(parent context.Context) (context.Context, context.CancelFunc)
		named, later string
	}{
		{"a deadline that passed", func(parent context.Context) (context.Context, context.CancelFunc) {
			return context.WithDeadline(parent, time.Time{})
		}, "ERROR" + running + "context deadline exceeded", passed},
		{"a deadline that passed on a test clock", func(parent context.Context) (context.Context, context.CancelFunc) {
			fake := clocktest.New(time.Now())
			ctx, cancel := envoyclock.WithShownTimeout(fake, parent, time.Second)
			fake.Advance(time.Second)
			return ctx, cancel
		}, "ERROR" + running + "context deadline exceeded", passed},
		{"a deadline that passes after the connection was lost", func(parent context.Context) (context.Context, context.CancelFunc) {
			bounded, cancel := context.WithTimeout(parent, 100*time.Millisecond)
			ctx, lose := context.WithCancelCause(bounded)
			lose(bus.ErrConnectionLost)
			return ctx, cancel
		}, "WARN" + running + bus.ErrConnectionLost.Error(), lost},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logger, records := jsonLogger(t)
			w, _, releaseCallback := enteredCallbackWatcher(t, kvwatch.WithLogger(logger), kvwatchtest.WithoutStreamProbe())
			ctx, cancel := row.bounded(t.Context())
			defer cancel()
			testwait.Returns(t, "EndWithin at its deadline while a cache callback still runs", func() { w.EndWithin(ctx) })
			if got := strings.Join(warnings(records()), ", "); got != row.named {
				t.Fatalf("EndWithin returned after it logged %q, want %q", got, row.named)
			}
			releaseCallback()
			want := row.named + ", " + row.later
			eventually(t, "the end to go on behind EndWithin once the callback returned", func() bool {
				return strings.Join(warnings(records()), ", ") == want
			})
		})
	}
}

func TestEndWithinWaitsPastALostConnectionForTheWholeEnd(t *testing.T) {
	t.Parallel()
	logger, records := jsonLogger(t)
	w, _, releaseCallback := enteredCallbackWatcher(t, kvwatch.WithLogger(logger), kvwatchtest.WithoutStreamProbe())
	bounded, cancelBound := context.WithDeadline(t.Context(), time.Now().Add(time.Hour))
	defer cancelBound()
	ctx, lose := context.WithCancelCause(bounded)
	lose(bus.ErrConnectionLost)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.EndWithin(ctx)
	}()
	eventually(t, "the end to name the callback that still runs", func() bool { return len(warnings(records())) == 1 })
	testwait.Quiet(t, "EndWithin's return while its callback still runs and its deadline is an hour away", ended, 200*time.Millisecond,
		"a lost connection does not end its wait")
	releaseCallback()
	testwait.Receive(t, "EndWithin to return once the callback returned", ended)
	want := strings.Join([]string{
		"WARN test cache watcher end found a watch or its callback still running: " + bus.ErrConnectionLost.Error(),
		"WARN test cache watcher's consumer was left to the server: the connection was lost before its delete: " +
			bus.Reconnecting(fmt.Errorf("delete its consumer: %w", bus.ErrConnectionLost)).Error(),
	}, ", ")
	if got := strings.Join(warnings(records()), ", "); got != want {
		t.Fatalf("EndWithin returned after it logged %q, want %q", got, want)
	}
}
