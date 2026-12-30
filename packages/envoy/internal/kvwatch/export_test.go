package kvwatch

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

func WatchOn(w *Watcher, kv bus.KeyValue) error {
	return w.watch(context.Background(), kv, 0, false)
}

func WatchUnder(w *Watcher, run context.Context, kv bus.KeyValue) error {
	return w.watch(run, kv, 0, false)
}

func RereadUnder(w *Watcher, run context.Context, kv bus.KeyValue, generation uint64) error {
	return w.watch(run, kv, generation, false)
}

func Generation(w *Watcher) uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.generation
}

func RereadOn(w *Watcher, kv bus.KeyValue, generation uint64) error {
	return w.watch(context.Background(), kv, generation, false)
}

func TakeWithinAfter[T any](ctx context.Context, c <-chan T, ended func()) (T, bool) {
	return takeWithinAfter(ctx, c, ended)
}

func SetStreamReads(w *Watcher, n uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.streamReads = n
}

// Waiting reports whether w's current read waits for its consumer to deliver the newest record of
// its keys (completeRead's settle): from when the wait is armed until it ends.
func Waiting(w *Watcher) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return !w.waitSince.IsZero()
}
