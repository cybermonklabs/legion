package session

import (
	"time"

	"github.com/nats-io/nats.go"

	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// SetupNATS is setupNATS for the package's external tests, so they connect to the package's shared
// test NATS in an account of their own.
var SetupNATS = setupNATS

// UntilGiveUp is untilGiveUp for the package's external tests: the request wait a registry handle
// takes (WithSessionRequestWait) where a row needs each of its calls answered.
var UntilGiveUp = untilGiveUp

// GivenUpClient is givenUpClient for the package's external tests.
var GivenUpClient = givenUpClient

// GivenUpRegistryOptions is givenUpRegistryOptions for the package's external tests.
var GivenUpRegistryOptions = givenUpRegistryOptions

// GivenUpRegistry is givenUpRegistry for the package's external tests.
var GivenUpRegistry = givenUpRegistry

// withSessionTimerClock sets the clock the registry's expiry timer runs on (armExpiryLocked), the
// wall clock unless a test sets another: a fake the test moves itself, or one nothing moves, on
// which the timer is armed and never fires. It is test-only: no deployment sets it.
func withSessionTimerClock(c envoyclock.Clock) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.clock = c }
}

// withKnownSessionRetry shortens the waits between the background repair's attempts, so a test
// meets the attempt that repairs the store without waiting out the production schedule
// (knownBucketRetryFirst, knownBucketRetryMax). It is test-only: no deployment changes them.
func withKnownSessionRetry(first, longest time.Duration) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		o.retryFirst, o.retryMax = first, longest
	}
}

// withKnownSessionWatch adds options to the ones the store's watcher is built with: a clock that
// moves past the stale bound (kvwatch.WithNow), say. It is test-only: no deployment sets them.
func withKnownSessionWatch(options ...kvwatch.Option) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		o.watch = append(o.watch, options...)
	}
}

// withKnownSessionOpenings hands seen the JetStream context of each attempt the store makes to
// open its bucket (openBucket), at the start and in the background repair alike, before the
// attempt sends anything through it, so a test reads from a request of its own the wait the
// attempt's requests are given (knownJetStream). A watcher's move to another connection (Rewatch)
// opens no such context. It is test-only: no deployment sets it.
func withKnownSessionOpenings(seen func(nats.JetStreamContext)) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.openings = seen }
}
