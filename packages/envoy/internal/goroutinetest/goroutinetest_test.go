package goroutinetest_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/goroutinetest"
)

// A test that waits for a goroutine to return passes at once, checking nothing, if Live never finds
// a goroutine that is still running, so Live must find one while it runs and lose it once it returns.
// Trace answers that goroutine's own trace while it runs, and says it returned once it has.
func TestLiveFollowsAGoroutineUntilItReturns(t *testing.T) {
	ids := make(chan uint64)
	release := make(chan struct{})
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		parkUntil(ids, release)
	}()
	id := <-ids
	if !goroutinetest.Live(id) {
		t.Fatalf("goroutine %d is parked on a channel, and Live reports it returned", id)
	}
	header := fmt.Sprintf("goroutine %d [", id)
	if trace, live := goroutinetest.Trace(id); !live || !strings.HasPrefix(trace, header) || !strings.Contains(trace, "goroutinetest_test.parkUntil(") {
		t.Fatalf("goroutine %d is parked in parkUntil, and Trace answers %t with\n%s", id, live, trace)
	}
	close(release)
	<-returned
	deadline := time.Now().Add(5 * time.Second)
	for goroutinetest.Live(id) {
		if time.Now().After(deadline) {
			t.Fatalf("goroutine %d returned 5 s ago, and Live still reports it running", id)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if trace, live := goroutinetest.Trace(id); live || trace != fmt.Sprintf("goroutine %d has returned", id) {
		t.Fatalf("goroutine %d has returned, and Trace answers %t with %q", id, live, trace)
	}
}

// parkUntil sends its goroutine's id and then parks on release, so from the send on the goroutine
// is inside a frame of this name for the trace to show.
//
//go:noinline
func parkUntil(ids chan<- uint64, release <-chan struct{}) {
	ids <- goroutinetest.ID()
	<-release
}

func startHeld(release <-chan struct{}, returned chan<- struct{}) {
	go func() {
		defer close(returned)
		<-release
	}()
}

// A test that requires a call to leave nothing running that a function started passes at once,
// checking nothing, if StartedBy never finds such a goroutine. So StartedBy must find the one the
// function started from the given goroutine while it runs, leave out the one it started from
// another goroutine, and lose it once it returns.
func TestStartedByFindsWhatAFunctionStartedFromOneGoroutineUntilItReturns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		returned := make(chan struct{})
		elsewhereReturned := make(chan struct{})
		elsewhere := make(chan uint64, 1)
		go func() {
			startHeld(release, elsewhereReturned)
			elsewhere <- goroutinetest.ID()
		}()
		startHeld(release, returned)
		creator := goroutinetest.ID()
		synctest.Wait()
		other := <-elsewhere
		if started := goroutinetest.StartedBy(startHeld, creator); len(started) != 1 {
			t.Errorf("StartedBy found %d goroutines startHeld started from goroutine %d, want 1:\n%s", len(started), creator, strings.Join(started, "\n\n"))
		}
		if started := goroutinetest.StartedBy(startHeld, other); len(started) != 1 {
			t.Errorf("StartedBy found %d goroutines startHeld started from goroutine %d, want 1:\n%s", len(started), other, strings.Join(started, "\n\n"))
		}
		close(release)
		synctest.Wait()
		if started := goroutinetest.StartedBy(startHeld, creator); len(started) != 0 {
			t.Fatalf("StartedBy still finds returned goroutines:\n%s", strings.Join(started, "\n\n"))
		}
	})
}
