package session

import (
	"time"

	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// SetupNATS is setupNATS for the package's external tests, so they connect to the package's shared
// test NATS in an account of their own.
var SetupNATS = setupNATS

// withSessionFakeClock sets both the registry's time readings and its expiry timers.
func withSessionFakeClock(c envoyclock.Clock) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		o.now, o.clock = c.Now, c
	}
}

// withKnownSessionTimers sets the store's repair waits and sweep and marker-pass ticks without
// changing its record timestamps.
func withKnownSessionTimers(c envoyclock.Clock) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.clock = c }
}

// withKnownSessionRetry shortens the waits between the background repair's attempts, so a test
// meets the attempt that repairs the store without waiting out the production schedule
// (knownBucketRetryFirst, knownBucketRetryMax). It is test-only: no deployment changes them.
func withKnownSessionRetry(first, longest time.Duration) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		o.retryFirst, o.retryMax = first, longest
	}
}

// withKnownSessionOpenClock sets the clock that arms the deadline of each open attempt's first
// bucket lookup (openKnownBucket), apart from the repair timers and the record timestamps. It is
// test-only: no deployment sets it.
func withKnownSessionOpenClock(c envoyclock.Clock) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.openClock = c }
}

// withKnownSessionWatch adds options to the ones the store's watcher is built with: a clock that
// moves past the stale bound (kvwatch.WithNow), say. It is test-only: no deployment sets them.
func withKnownSessionWatch(options ...kvwatch.Option) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		o.watch = append(o.watch, options...)
	}
}
