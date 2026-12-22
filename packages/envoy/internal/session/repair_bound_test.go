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
// moves the store's clock past the deadline the attempt arms on it, repairAttemptTimeout after the
// attempt began. The retry must release repairMu without stopping the store, and its next attempt
// must arm a deadline of its own.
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

			timers := clocktest.New(time.Now())
			opts := knownSessionsOpts{
				replicas:   1,
				now:        time.Now,
				clock:      timers,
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
			timers.AwaitArmedAt(t, "the first background repair", timers.Now().Add(retryWait))
			timers.Advance(retryWait)
			testwait.Receive(t, "the proxy to withhold the bucket "+tc.name, held.Held())
			timers.AwaitArmedAt(t, "the first attempt's deadline", timers.Now().Add(repairAttemptTimeout))
			if _, unlocked := repairState(); unlocked {
				t.Fatal("repairMu was not held while the bucket request was unanswered")
			}

			timers.Advance(repairAttemptTimeout)
			testwait.Eventually(t, "repairMu to be released once the "+tc.name+" attempt's deadline passed", func() bool {
				_, unlocked := repairState()
				return unlocked
			})
			select {
			case <-known.stopped:
				t.Fatal("the attempt's deadline stopped the store")
			default:
			}

			// The request stays withheld. The next attempt must count its deadline from its own
			// start, not inherit the one that passed.
			timers.AwaitArmedAt(t, "the retry's wait after the failed attempt", timers.Now().Add(retryWait))
			timers.Advance(retryWait)
			timers.AwaitArmedAt(t, "the next attempt's own deadline", timers.Now().Add(repairAttemptTimeout))
		})
	}
}
