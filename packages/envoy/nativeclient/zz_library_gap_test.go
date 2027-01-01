package nativeclient_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// A message that the holder's login does not see expires unread. The role service stops in the middle of that, stays away and comes back.
// The holder is the library. Its heartbeat goes to the read service, which is another program. So where the gap was noted before a stop of more than
// five minutes, nothing brings it while that service answers. The next change of INFRA-8535 mends that; take the condition out there.
func TestZZTheLibraryHearsOfAGapWhoseEndAStopCuts(t *testing.T) {
	for _, stop := range []struct {
		name, call string
		after      bool
	}{
		{"before the sender is told", "Notices.Store", false},
		{"before the gap is noted", "Leases.Write", false},
		{"before the delete", "Mail.End", false},
		{"after the delete, before the push", "Mail.End", true},
	} {
		for name, all := range map[string]bool{"the role service alone is away": false, "the read service is away too": true} {
			for _, away := range []time.Duration{time.Minute, 10 * time.Minute} {
				t.Run(stop.name+", "+name+", "+away.String(), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						var armed, down atomic.Bool
						svc := newRealServiceOn(t, func(stores *roleservice.Stores) {
							*stores = storetest.Around(*stores, func(_ context.Context, call storetest.Call, do func() error) error {
								if down.Load() {
									return rolemailbox.ErrTryAgain
								}
								if !armed.Load() || call.Name != stop.call {
									return do()
								}
								armed.Store(false)
								if stop.after {
									if err := do(); err != nil {
										t.Errorf("%s = %v", call.Name, err)
									}
								}
								down.Store(true)
								return rolemailbox.ErrTryAgain
							})
						})
						svc.treat = func(c *realCall, _ int) *realTreatment {
							if down.Load() && (all || c.verb != native.HeartbeatVerb) {
								return &realTreatment{loseRequest: true}
							}
							return nil
						}
						r := newRealRigOn(t, svc, mySession, myProcess, "", reviewer)
						svc.world.Private("SECRET", rolelease.No)
						svc.sendFrom(reviewer, "hidden", "SECRET")
						svc.world.Pass(rolelease.CopyAge - time.Minute)
						r.start(t)
						after(5 * time.Second)
						armed.Store(true)
						for range 40 {
							if down.Load() {
								break
							}
							after(5 * time.Second)
						}
						if !down.Load() || len(r.host.of(reviewer)) != 0 {
							t.Fatalf("the service has stopped: %t, and the host got %d items, want a stop and none", down.Load(), len(r.host.of(reviewer)))
						}
						after(away)
						calls := len(svc.calls)
						down.Store(false)
						svc.startsEngine()
						back := time.Now()
						heard := func() (at time.Time) {
							for _, g := range r.host.of(reviewer) {
								if !g.Item.Gap.IsZero() {
									return g.At
								}
							}
							return at
						}
						for range 240 {
							if !heard().IsZero() {
								break
							}
							after(time.Minute)
						}
						reads := 0
						for _, c := range svc.calls[calls:] {
							if c.verb == native.RoleCallVerbCatchup {
								reads++
							}
						}
						noted := svc.leaseOf(reviewer).GapAt
						if at := heard(); at.IsZero() {
							svc.send(reviewer, "later")
							after(time.Minute)
							t.Logf("ZZL %s, %s, %s: NOT HEARD in 4 hours, %d reads; the gap is noted %t, %d copies left; with the next message it is heard: %t",
								stop.name, name, away, reads, !noted.IsZero(), svc.unread(reviewer), !heard().IsZero())
							if stop.call != "Mail.End" || all || away <= 5*time.Minute {
								t.Error("the holder does not hear of the gap within four hours")
							}
						} else {
							t.Logf("ZZL %s, %s, %s: heard %s after the service was back, %d reads", stop.name, name, away, at.Sub(back).Round(time.Second), reads)
						}
					})
				})
			}
		}
	}
}
