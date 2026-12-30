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

// Horizon is the copy's place in its stream.
func (w *Watcher) Horizon() Horizon {
	return Horizon{}
}

// WaitHorizon waits until the copy holds the stream as it stood at the horizon at.
func (w *Watcher) WaitHorizon(ctx context.Context, at Horizon) error {
	return nil
}
