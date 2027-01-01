// Package githubapptest holds the options of a githubapp client that only tests set.
package githubapptest

import (
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
)

// WithRateLimitClock sets the client's RateLimitClock. A test passes a clock whose moment is the one
// its stand-in for GitHub stamps its rate-limited answers from, so the wait the client reads is
// exact, and on which the bound of the limit's write falls only where the test moves it.
func WithRateLimitClock(c clock.Clock) githubapp.Option {
	return func(client *githubapp.Client) { client.RateLimitClock = c }
}

// WithRequestDeadline sets the client's RequestDeadline: a test's give-up, or no end, for a test
// whose stand-in for GitHub holds a call for as long as the test's own waits last.
func WithRequestDeadline(deadline clock.Deadline) githubapp.Option {
	return func(client *githubapp.Client) { client.RequestDeadline = deadline }
}
