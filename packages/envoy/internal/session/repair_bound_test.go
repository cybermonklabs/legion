package session

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheRetrysAttemptLetsItsLockGoAtItsBound withholds a bucket lookup or create at the proxy and
// ends the attempt on its own fake clock. The retry must release repairMu without stopping the
// store, then start a second attempt with a fresh bound.
func TestTheRetrysAttemptLetsItsLockGoAtItsBound(t *testing.T) {
	t.Parallel()
	const retryWait = time.Second
	for _, tc := range []struct {
		name    string
		subject string
	}{
		{name: "create", subject: "$JS.API.STREAM.CREATE.KV_" + bus.KnownSessionBucket},
		{name: "lookup", subject: "$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proxy := testnats.StartProxy(t, testnats.URL(t))
			// The connection belongs to a client whose clock nothing moves before the test's
			// give-up (bustest.HeldClient), so no bound of the bus's own, such as the create's
			// start hang guard, ends the attempt in place of the attempt's deadline. It is a
			// fixture's (bustest.Fixture), so the open sends the create no listener sends.
			client := bustest.HeldClient(t, proxy.URL())
			conn := bustest.Fixture(client.Connection())
			held := proxy.Withhold(tc.subject, "")
			t.Cleanup(held.Release)

			retries := clocktest.New(time.Now())
			attemptClock := clocktest.New(time.Now())
			attempts := make(chan context.Context, 2)
			opts := knownSessionsOpts{
				replicas: 1,
				now:      time.Now,
				clock:    retries,
				attemptBound: func(ctx context.Context) (context.Context, context.CancelFunc) {
					attempt, cancel := attemptClock.WithTimeout(ctx, repairAttemptTimeout)
					attempts <- attempt
					return attempt, cancel
				},
				retryFirst: retryWait,
				retryMax:   retryWait,
				// Neither nats.go's request timeout nor a serving call may release the lock
				// in place of the attempt's own deadline.
				openWait:  testwait.PastTheRun,
				serveWait: testwait.PastTheRun,
			}
			// Start in the state left by an open that failed, without making the startup
			// attempt part of the proxy's hold. This account has no known-session bucket.
			known := newKnownSessions(conn, opts)

			probe, cancelProbe := context.WithCancel(context.Background())
			cancelProbe()
			// A canceled probe takes a free ctxlock.Mutex immediately and never waits for
			// a held one.
			repairState := func() (running, unlocked bool) {
				if err := known.repairMu.LockContext(probe); err != nil {
					return false, false
				}
				defer known.repairMu.Unlock()
				return known.repairing, true
			}
			t.Cleanup(func() {
				known.StopWatch()
				// Close before releasing the withheld publishes, so abandoned native calls
				// finish without sending a late create into the account.
				bustest.Close(t, client)
				testwait.Eventually(t, "the background repair to stop", func() bool {
					running, unlocked := repairState()
					return unlocked && !running
				})
			})

			known.armRepair(retryWait)
			retries.AwaitArmed(t, "the first background repair", 1)
			retries.Advance(retryWait)
			testwait.Receive(t, "the proxy to withhold the bucket "+tc.name, held.Held())
			if _, unlocked := repairState(); unlocked {
				t.Fatal("repairMu was not held while the bucket request was unanswered")
			}

			attemptClock.Advance(repairAttemptTimeout)
			testwait.Eventually(t, "repairMu to be released once the "+tc.name+" attempt's bound ended", func() bool {
				_, unlocked := repairState()
				return unlocked
			})
			select {
			case <-known.stopped:
				t.Fatal("the attempt's bound stopped the store")
			default:
			}
			first := testwait.Receive(t, "the retry to ask for its first attempt bound", attempts)
			if err := first.Err(); err != context.DeadlineExceeded {
				t.Fatalf("the first attempt ended with %v, want its own deadline", err)
			}

			// A queued wake starts the next attempt even if the loop has not armed its
			// next backoff yet. Keep the request withheld and require a fresh budget.
			known.wake <- struct{}{}
			next := testwait.Receive(t, "the next retry to ask for its own attempt bound", attempts)
			if err := next.Err(); err != nil {
				t.Fatalf("the next attempt inherited the expired budget: %v", err)
			}
		})
	}
}
