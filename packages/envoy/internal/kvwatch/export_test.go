package kvwatch

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

func WithScanIdleTimeout(idle time.Duration) Option {
	return func(w *Watcher) { w.scanIdle = idle }
}

func ScanFilteredKeysOn(ctx context.Context, kv bus.KeyValue, keys []string, what string, idle time.Duration, idleClock clock.Clock, log *slog.Logger, visitLive func(Entry) error, opts ...ScanOption) (KeyScan, error) {
	return drainScan(ctx, kv, keys, true, what, idle, idleClock, log, visitLive, opts)
}

func WatchOn(w *Watcher, kv bus.KeyValue) error {
	return w.watch(context.Background(), kv, 0)
}

func WatchUnder(w *Watcher, run context.Context, kv bus.KeyValue) error {
	return w.watch(run, kv, 0)
}

func RereadUnder(w *Watcher, run context.Context, kv bus.KeyValue, generation uint64) error {
	return w.watch(run, kv, generation)
}

func Generation(w *Watcher) uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.generation
}

func RereadOn(w *Watcher, kv bus.KeyValue, generation uint64) error {
	return w.watch(context.Background(), kv, generation)
}

// Waiting reports whether w's current read waits past its scan's end for its consumer to deliver
// the newest record of its keys, or the keys it is owed: from when the wait is armed until it ends.
func Waiting(w *Watcher) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return !w.waitSince.IsZero()
}
