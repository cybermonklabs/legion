package kvwatch

import (
	"context"
	"errors"
	"time"
)

// Horizon is a place in the stream that a Watcher's copy follows: the creation time of the stream,
// and a sequence in it.
type Horizon struct {
	Stream  time.Time
	Applied uint64
}

// ErrStreamReplaced is WaitHorizon's answer when the copy follows a stream created after the
// stream of the horizon it waits for.
var ErrStreamReplaced = errors.New("kvwatch: the stream was replaced")

// Horizon is the copy's place in its stream: the creation time of the stream it reads, and the
// sequence of the last entry it applied.
func (w *Watcher) Horizon() Horizon {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return Horizon{Stream: w.stream, Applied: w.applied}
}

// WaitHorizon waits until the copy follows the stream of at after a complete read and holds that
// stream whole through at.Applied, and returns the creation time of the stream it follows then.
// The copy holds the stream whole through a sequence once it has applied an entry at or past it
// that its consumer sent with no entry behind it, or completed a read of the stream as it stood at
// or past it. Such a copy holds every key the bucket held at at.Applied and still holds. A copy
// that has only applied at.Applied does not: the stream keeps one entry for each key, so a key
// written again before the consumer reached its older entry is missing from the copy until its
// newer entry arrives. A copy that re-reads the stream, or has stopped following it, holds no such
// place, and WaitHorizon waits on. A zero at.Stream takes the stream the copy follows.
// WaitHorizon returns ErrStreamReplaced when the copy follows a stream created after at.Stream,
// and ctx's error when ctx ends first.
func (w *Watcher) WaitHorizon(ctx context.Context, at Horizon) (time.Time, error) {
	w.mu.Lock()
	for {
		switch {
		case !at.Stream.IsZero() && w.stream.After(at.Stream):
			w.mu.Unlock()
			return time.Time{}, ErrStreamReplaced
		case w.following && (at.Stream.IsZero() || w.stream.Equal(at.Stream)) && w.wholeThrough >= at.Applied:
			stream := w.stream
			w.mu.Unlock()
			return stream, nil
		}
		if w.appliedChanged == nil {
			w.appliedChanged = make(chan struct{})
		}
		applied, completed := w.appliedChanged, w.completeChanged
		w.mu.Unlock()
		select {
		case <-applied:
		case <-completed:
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		}
		w.mu.Lock()
	}
}

func (w *Watcher) holdWhole(epoch, seq uint64) {
	if epoch == w.epoch && seq > w.wholeThrough {
		w.wholeThrough = seq
		w.wakeApplied()
	}
}
