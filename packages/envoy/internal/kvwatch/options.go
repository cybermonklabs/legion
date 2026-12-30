package kvwatch

import (
	"log/slog"
	"time"
)

type Option func(*Watcher)

const defaultRequestWait = 10 * time.Second

func WithLogger(log *slog.Logger) Option {
	return func(w *Watcher) { w.log = log }
}

func WithRequestWait(d time.Duration) Option {
	return func(w *Watcher) {
		if d > 0 {
			w.requestWait = d
		}
	}
}

func WithKeys(keys string) Option {
	return func(w *Watcher) { w.keys = keys }
}

type Backoff struct {
	First, Max time.Duration
}

func (b Backoff) Wait(n int) time.Duration {
	wait := b.First
	for ; n > 0 && wait < b.Max; n-- {
		wait *= 2
	}
	return min(wait, b.Max)
}

func WithRereadBackoff(backoff Backoff) Option {
	return func(w *Watcher) {
		w.rereadBackoff = backoff
		w.scanIdle = BackoffScanIdleTimeout
	}
}

type Timer interface{ Stop() bool }

type AfterFunc func(d time.Duration, f func()) Timer

func WithAfterFunc(after AfterFunc) Option {
	return func(w *Watcher) { w.after = after }
}

func WithScanIdleAfterFunc(after AfterFunc) Option {
	return func(w *Watcher) { w.idleAfter = after }
}

func WithBeforeApply(before func(Read)) Option {
	return func(w *Watcher) { w.beforeApply = before }
}

func WithNow(now func() time.Time) Option {
	return func(w *Watcher) { w.now = now }
}

func WithScanIdleTimeout(idle time.Duration) Option {
	return func(w *Watcher) { w.scanIdle = idle }
}

func WithRereadDelay(delay time.Duration) Option {
	return func(w *Watcher) { w.rereadWait = delay }
}

func WithStreamProbeInterval(interval time.Duration) Option {
	return func(w *Watcher) { w.probeInterval = interval }
}

func WithScheduledRead(interval time.Duration) Option {
	return func(w *Watcher) { w.scheduledInterval = interval }
}

// WithWholeBucketResume lets Rewatch retain a proven whole-bucket copy and replay missed revisions.
// It requires an unfiltered watch of a bucket that retains delete markers until MaxAge.
func WithWholeBucketResume() Option {
	return func(w *Watcher) { w.resumeOnRewatch = true }
}

func WithStaleBound(bound time.Duration) Option {
	return func(w *Watcher) { w.staleBound = bound }
}
