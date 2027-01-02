package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var ErrRefilling = errors.New("kvwatch: the cache has no complete read of its bucket recent enough to serve")

var ErrNotFromLeader = fmt.Errorf("kvwatch: %w", bus.ErrNotFromLeader)

const defaultStaleBound = 2 * time.Minute

func (w *Watcher) boundFor(maxAge time.Duration) time.Duration {
	if maxAge > 0 {
		return min(w.staleBound, maxAge/2)
	}
	return w.staleBound
}

func (w *Watcher) Servable() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.servable()
}

func (w *Watcher) servable() error {
	if w.completedOnce && (w.following || w.now().Sub(w.staleSince) <= w.bound) {
		return nil
	}
	return ErrRefilling
}

var ErrReadIncomplete = errors.New("kvwatch: no read of the bucket completed")

func (w *Watcher) ReadErr() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	since := w.incompleteSince
	if w.incompleteRuns == 0 {
		since = w.waitSince
	}
	if since.IsZero() {
		return nil
	}
	waiting := w.now().Sub(since)
	if waiting < w.bound {
		return nil
	}
	if w.incompleteRuns == 0 {
		awaited := "the newest record of its keys"
		if w.waitOwed {
			awaited = "keys that its bucket holds and its consumer has not delivered"
		}
		return fmt.Errorf("%s (KV bucket %s): %w for %s, past the %s stale bound: the read is still waiting for %s",
			w.name, w.bucket, ErrReadIncomplete, waiting.Round(time.Second), w.bound, awaited)
	}
	return fmt.Errorf("%s (KV bucket %s): %w for %s over %d reads, past the %s stale bound: %w",
		w.name, w.bucket, ErrReadIncomplete, waiting.Round(time.Second), w.incompleteRuns, w.bound, w.incompleteErr)
}

func (w *Watcher) WaitComplete(ctx context.Context) error {
	return w.waitFor(ctx, func() bool { return w.servable() == nil })
}

func (w *Watcher) WaitFollowing(ctx context.Context) error {
	return w.waitFor(ctx, func() bool { return w.following })
}

func (w *Watcher) waitFor(ctx context.Context, ready func() bool) error {
	for {
		w.mu.RLock()
		err, stopped, done, changed := w.err, w.stopped, ready(), w.completeChanged
		w.mu.RUnlock()
		switch {
		case err != nil:
			return err
		case done:
			return nil
		case stopped:
			return fmt.Errorf("%s watcher stopped before a read of its bucket completed", w.name)
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (w *Watcher) wakeComplete() {
	close(w.completeChanged)
	w.completeChanged = make(chan struct{})
}

func (w *Watcher) Following() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.following
}

// Unread returns the keys whose records the stream's leader listed and could not read when the cache was
// last read whole, without those that the watch delivered since. The cache can lack their rows, so a key's
// absence there does not show that the bucket lacks it.
func (w *Watcher) Unread() []string {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.unreadKeys.list()
}

// UnreadKey reports whether key is one of Unread.
func (w *Watcher) UnreadKey(key string) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.unreadKeys.has(key)
}

// Progress reports the leader's sampled state and how far the watch got before returning.
type Progress struct {
	CaughtUp bool
	Applied  uint64
	LastSeq  uint64
	State    bus.StreamState
}

func (w *Watcher) WaitCaughtUp(ctx context.Context, bound time.Duration) (Progress, error) {
	state, err := w.KV().ReadLeadersState(ctx)
	if errors.Is(err, bus.ErrNotFromLeader) {
		return Progress{}, fmt.Errorf("read %s's stream: %w", w.bucket, ErrNotFromLeader)
	}
	if err != nil {
		return Progress{}, err
	}
	expired := bound <= 0
	var passed <-chan struct{}
	if !expired {
		fired := make(chan struct{}, 1)
		timer := w.after(bound, notify(fired))
		defer timer.Stop()
		passed = fired
	}
	w.mu.Lock()
	epoch := w.epoch
	for {
		progress := Progress{Applied: w.applied, LastSeq: state.LastSeq, State: state}
		switch {
		case w.epoch != epoch || w.stream.IsZero() || !state.Created.Equal(w.stream):
			w.mu.Unlock()
			return progress, nil
		case state.Msgs == 0 || progress.Applied >= state.LastSeq:
			w.mu.Unlock()
			progress.CaughtUp = true
			return progress, nil
		case expired:
			w.mu.Unlock()
			return progress, nil
		}
		if w.appliedChanged == nil {
			w.appliedChanged = make(chan struct{})
		}
		changed := w.appliedChanged
		w.mu.Unlock()
		select {
		case <-changed:
		case <-passed:
			expired = true
		case <-ctx.Done():
			return progress, ctx.Err()
		}
		w.mu.Lock()
	}
}

func (w *Watcher) wakeApplied() {
	if w.appliedChanged != nil {
		close(w.appliedChanged)
		w.appliedChanged = nil
	}
}

func (w *Watcher) advanceApplied(epoch, seq uint64) {
	if epoch == w.epoch && seq > w.applied {
		w.applied = seq
		w.wakeApplied()
	}
}

func (w *Watcher) StaleEpisode() (since time.Time, servable bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.staleSince, w.servable() == nil
}

func (w *Watcher) Disconnected() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.disconnects++
	w.stopFollowing()
	w.clearScheduledArm()
}

func (w *Watcher) NeedsRead() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.stopped || w.following {
		return false
	}
	if !w.reading && w.rereadTimer == nil {
		return true
	}
	return w.err == nil && w.watcher == nil && w.rereadTimer != nil && connectionClosed(w.kv, nil)
}

func (w *Watcher) stopFollowing() {
	w.following = false
	w.reading = false
	w.markStale()
}

func (w *Watcher) markStale() {
	if w.staleSince.IsZero() {
		w.staleSince = w.now()
	}
}
