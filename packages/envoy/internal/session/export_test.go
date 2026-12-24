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

// GivenUpClient is givenUpClient for the package's external tests.
var GivenUpClient = givenUpClient

// GivenUpRegistry is givenUpRegistry for the package's external tests.
var GivenUpRegistry = givenUpRegistry

// withSessionTimerClock sets the clock the registry's expiry timer runs on (armExpiryLocked), the
// wall clock unless a test sets another: a fake the test moves itself, or one nothing moves, on
// which the timer is armed and never fires. It is test-only: no deployment sets it.
func withSessionTimerClock(c envoyclock.Clock) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.clock = c }
}

func withSessionFakeClock(c envoyclock.Clock) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		o.now, o.clock = c.Now, c
	}
}

func withKnownSessionRetry(first, longest time.Duration) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		o.retryFirst, o.retryMax = first, longest
	}
}

func withKnownSessionWatch(options ...kvwatch.Option) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		o.watch = append(o.watch, options...)
	}
}

// withKnownSessionOpenings hands seen the JetStream context of each attempt the store makes to
// open its bucket (openBucket), at the start and in the background repair alike, before the
// attempt sends anything through it, so a test reads the wait the attempt's requests are given
// (knownJetStream). A watcher's move to another connection (Rewatch) opens no such context. It is
// test-only: no deployment sets it.
func withKnownSessionOpenings(seen func(nats.JetStreamContext)) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.openings = seen }
}
