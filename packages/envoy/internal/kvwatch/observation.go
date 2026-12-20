package kvwatch

import (
	"context"
	"time"
)

// Observation excludes Servable's stale-cache grace. Generation changes when a new read
// installs, including a disconnect's recovery, so equal healthy samples can credit an interval.
type Observation struct {
	Generation uint64
	CaughtUp   bool
}

func (w *Watcher) Observe(ctx context.Context, bound time.Duration) (Observation, error) {
	if w == nil {
		return Observation{}, nil
	}
	w.mu.RLock()
	generation, following := w.generation, w.following && !w.stopped && w.err == nil
	w.mu.RUnlock()
	if !following {
		return Observation{Generation: generation}, nil
	}
	progress, err := w.WaitCaughtUp(ctx, bound)
	w.mu.RLock()
	defer w.mu.RUnlock()
	return Observation{
		Generation: w.generation,
		CaughtUp:   err == nil && progress.CaughtUp && w.following && !w.stopped && w.err == nil && generation == w.generation,
	}, err
}
