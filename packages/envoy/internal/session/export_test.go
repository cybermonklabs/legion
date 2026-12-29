package session

import (
	"time"

	"github.com/nats-io/nats.go"

	envoyclock "github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
)

// SetupNATS is setupNATS for the package's external tests.
var SetupNATS = setupNATS

// GivenUpRegistry is givenUpRegistry for the package's external tests.
var GivenUpRegistry = givenUpRegistry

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

func withKnownSessionOpenings(wrap func(nats.JetStreamContext) nats.JetStreamContext) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.openings = wrap }
}
