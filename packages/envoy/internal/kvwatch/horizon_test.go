package kvwatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWaitHorizonReturnsOnlyWhileTheCopyFollowsTheStreamWholeThroughTheSequence(t *testing.T) {
	t.Parallel()
	created := time.Unix(1798000000, 0)
	at := Horizon{Stream: created, Applied: 7}
	for _, test := range []struct {
		name      string
		following bool
		stream    time.Time
		applied   uint64
		whole     uint64
		at        Horizon
		want      error
	}{
		{"whole at the sequence", true, created, 7, 7, at, nil},
		{"whole past the sequence", true, created, 9, 9, at, nil},
		{"any stream", true, created, 0, 0, Horizon{}, nil},
		{"behind the sequence", true, created, 6, 6, at, context.Canceled},
		{"applied past the sequence, whole only behind it", true, created, 9, 6, at, context.Canceled},
		{"re-reading the stream", false, created, 9, 9, at, context.Canceled},
		{"re-reading, any stream", false, created, 9, 9, Horizon{}, context.Canceled},
		{"no stream yet", true, time.Time{}, 9, 9, at, context.Canceled},
		{"an older stream", true, created.Add(-time.Hour), 9, 9, at, context.Canceled},
		{"a newer stream", true, created.Add(time.Hour), 9, 9, at, ErrStreamReplaced},
	} {
		w := &Watcher{completeChanged: make(chan struct{}), following: test.following, stream: test.stream, applied: test.applied, wholeThrough: test.whole}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		stream, err := w.WaitHorizon(ctx, test.at)
		if !errors.Is(err, test.want) || (err == nil && !stream.Equal(test.stream)) || (err != nil && !stream.IsZero()) {
			t.Errorf("%s: WaitHorizon(%+v) = %s, %v; want %v, with the stream the copy follows when it returns nil", test.name, test.at, stream, err, test.want)
		}
	}
}

func TestWaitHorizonWakesOnceTheCopyFollowsWholeThroughTheSequence(t *testing.T) {
	t.Parallel()
	created := time.Unix(1798000000, 0)
	wakes := func(name string, w *Watcher, change func()) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := w.WaitHorizon(ctx, Horizon{Stream: created, Applied: 5})
			done <- err
		}()
		testwait.Eventually(t, name+": WaitHorizon to wait", func() bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.appliedChanged != nil
		})
		w.mu.Lock()
		change()
		w.mu.Unlock()
		if err := <-done; err != nil {
			t.Errorf("%s: WaitHorizon = %v, want it to return once the copy holds the stream whole through sequence 5", name, err)
		}
	}
	applying := &Watcher{completeChanged: make(chan struct{}), epoch: 1, stream: created, following: true, applied: 5, wholeThrough: 3}
	wakes("the copy holds the stream whole through sequence 5", applying, func() { applying.holdWhole(1, 5) })
	reading := &Watcher{completeChanged: make(chan struct{}), epoch: 1, stream: created, applied: 5, wholeThrough: 5}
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
