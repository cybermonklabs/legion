package nativeclient_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

// The other tests run where time itself is simulated, so none of them sees a wait that passes the
// session's clock by. Here the two part: time goes on while the session's clock stands.
func TestEveryWaitIsOnTheSessionsClock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer, tester)
		c := clocktest.New(time.Now())
		r.config.Clock = c
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbClaim && q.Role == tester && n == 1:
				return &treatment{loseAnswer: true}
			case q.Verb == native.HeartbeatVerb && n == 1:
				return &treatment{delay: 30 * time.Second}
			}
			return nil
		}
		calls := 0
		r.host.answers = func(*given) *nativeclient.Answer {
			if calls++; calls == 1 {
				return &nativeclient.NotNow
			}
			return nil
		}
		r.svc.store(reviewer, "one")

		type seen struct{ heartbeats, claims, reads, items int }
		stands := func(when string, want seen) {
			t.Helper()
			for _, d := range []time.Duration{time.Second, time.Hour} {
				after(d)
				got := seen{
					len(r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})), len(r.svc.sent(native.RoleCallVerbClaim, tester)),
					len(r.svc.sent(native.RoleCallVerbRead, reviewer)), len(r.host.of(reviewer)),
				}
				if got != want {
					t.Errorf("%s, %s later while the session's clock stands: %+v, want %+v", when, d, got, want)
				}
			}
		}
		r.start(t)
		stands("after the start", seen{1, 1, 0, 1})
		c.Advance(7 * time.Second)
		stands("after 7 seconds", seen{1, 2, 0, 2})
		c.Advance(82 * time.Second)
		stands("a second before the heartbeat's period ends", seen{1, 2, 0, 2})
		c.Advance(time.Second)
		stands("after the heartbeat's period", seen{2, 2, 1, 2})
		c.Advance(90 * time.Second)
		stands("after its second period", seen{3, 2, 2, 2})

		ended := make(chan struct{})
		go func() {
			defer close(ended)
			r.End(context.Background())
		}()
		after(time.Hour)
		select {
		case <-ended:
			t.Error("the end did not wait for the item that the host has, on the session's clock")
		default:
		}
		c.Advance(nativeclient.DefaultTimes().End)
		after(time.Second)
		select {
		case <-ended:
		default:
			t.Error("the end goes on past its bound")
			r.Close()
		}
	})
}
