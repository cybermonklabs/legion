package kvwatch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWaitHorizonReturnsOnlyWhileTheCopyFollowsTheStreamThroughTheSequence(t *testing.T) {
	t.Parallel()
	created := time.Unix(1798000000, 0)
	at := Horizon{Stream: created, Applied: 7}
	for _, test := range []struct {
		name      string
		following bool
		stream    time.Time
		applied   uint64
		at        Horizon
		want      error
	}{
		{"at the sequence", true, created, 7, at, nil},
		{"past the sequence", true, created, 9, at, nil},
		{"any stream", true, created, 0, Horizon{}, nil},
		{"behind the sequence", true, created, 6, at, context.Canceled},
		{"re-reading the stream", false, created, 9, at, context.Canceled},
		{"re-reading, any stream", false, created, 9, Horizon{}, context.Canceled},
		{"no stream yet", true, time.Time{}, 9, at, context.Canceled},
		{"an older stream", true, created.Add(-time.Hour), 9, at, context.Canceled},
		{"a newer stream", true, created.Add(time.Hour), 9, at, ErrStreamReplaced},
	} {
		w := &Watcher{completeChanged: make(chan struct{}), following: test.following, stream: test.stream, applied: test.applied}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := w.WaitHorizon(ctx, test.at); !errors.Is(err, test.want) {
			t.Errorf("%s: WaitHorizon(%+v) = %v, want %v", test.name, test.at, err, test.want)
		}
	}
}

func TestWaitHorizonWakesOnceTheCopyFollowsThroughTheSequence(t *testing.T) {
	t.Parallel()
	created := time.Unix(1798000000, 0)
	wakes := func(name string, w *Watcher, change func()) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- w.WaitHorizon(ctx, Horizon{Stream: created, Applied: 5}) }()
		w.mu.Lock()
		change()
		w.mu.Unlock()
		if err := <-done; err != nil {
			t.Errorf("%s: WaitHorizon = %v, want it to return once the copy holds sequence 5", name, err)
		}
	}
	applying := &Watcher{completeChanged: make(chan struct{}), epoch: 1, stream: created, following: true, applied: 3}
	wakes("the copy applies sequence 5", applying, func() { applying.advanceApplied(1, 5) })
	reading := &Watcher{completeChanged: make(chan struct{}), epoch: 1, stream: created, applied: 5}
	wakes("the copy completes its read", reading, func() {
		reading.following = true
		reading.wakeComplete()
	})
}

func TestAWatchersHorizonIsItsStreamAndTheLastSequenceItApplied(t *testing.T) {
	t.Parallel()
	created := time.Unix(1798000000, 0)
	w := &Watcher{completeChanged: make(chan struct{}), epoch: 1, stream: created, applied: 3}
	w.advanceApplied(1, 8)
	if got := w.Horizon(); !got.Stream.Equal(created) || got.Applied != 8 {
		t.Errorf("Horizon() = %+v, want the stream created at %s and sequence 8", got, created)
	}
}

func TestACopysMaxRevisionIsTheHighestRevisionItHoldsForAnyKey(t *testing.T) {
	t.Parallel()
	c := NewCopy(Rows[string]{})
	if got := c.MaxRevision(); got != 0 {
		t.Errorf("an empty copy's MaxRevision() = %d, want 0", got)
	}
	c.store("a", "a", 3)
	c.store("b", "b", 9)
	c.evict("c", 11)
	if got := c.MaxRevision(); got != 11 {
		t.Errorf("MaxRevision() = %d, want 11, the revision of c's removal", got)
	}
	c.Forget("c")
	if got := c.MaxRevision(); got != 9 {
		t.Errorf("MaxRevision() after c is forgotten = %d, want 9", got)
	}
}
