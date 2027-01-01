package roleservice_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// The service stops in the middle of an expiry, and a later pass finishes it. No mail waits, so only the gap is news for the holder that runs.
// The next change of INFRA-8535 pushes for a gap that was noted before a stop of more than five minutes (known). Take the mark out there.
func TestZZAHolderIsPushedForAGapThatIsFinishedLate(t *testing.T) {
	for _, stop := range []struct {
		name, call string
		after      bool
		known      bool
	}{
		{"before it tells the sender", "Notices.Store", false, false},
		{"before it notes the gap", "Leases.Write", false, false},
		{"before it deletes the copy", "Mail.End", false, true},
		{"before it pushes", "Mail.End", true, true},
	} {
		for _, down := range []time.Duration{time.Minute, 10 * time.Minute, 10 * time.Hour} {
			t.Run(stop.name+", for "+down.String(), func(t *testing.T) {
				s := newPassScene(t)
				a := agent("ses_a")
				held := native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: s.claims("reviewer", a.Session, native.RoleClaimModeSoft)}
				s.stores("reviewer", "m1")
				s.world.Pass(rolelease.CopyAge)
				s.world.Seen(a.Session, "p")
				stopped := false
				dies := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
					if stopped {
						return rolemailbox.ErrTryAgain
					}
					if call.Name != stop.call {
						return do()
					}
					stopped = true
					if stop.after {
						if err := do(); err != nil {
							t.Errorf("%s = %v", call.Name, err)
						}
					}
					return rolemailbox.ErrTryAgain
				}))
				if err := dies.Pass(t.Context()); err == nil || !stopped {
					t.Fatalf("the pass that stops = %v, stopped %t", err, stopped)
				}
				before := len(s.world.Pushes())
				s.engine = s.on(s.world.Stores())
				zzPassAt(s, down)
				zzPassAt(s, time.Minute)
				pushed := len(s.world.Pushes()) - before
				for range 9 {
					zzPassAt(s, time.Minute)
				}
				then := len(s.world.Pushes())
				for range 3 {
					zzPassAt(s, time.Minute)
				}
				more, page := len(s.world.Pushes())-then, zzPage(s, a, held)
				t.Logf("ZZG %s, for %s: %d pushes in two passes, %d after eleven minutes, %d copies left, the gap is shown: %t, %d notices",
					stop.name, down, pushed, more, s.waiting("reviewer"), page.GapAt != 0, s.stored(senderNotice, ""))
				if pushed == 0 && !(stop.known && down > 5*time.Minute) {
					t.Error("the holder hears of the gap by no push")
				}
				if more != 0 || s.waiting("reviewer") != 0 || page.GapAt == 0 || s.stored(senderNotice, "") != 1 {
					t.Errorf("%d pushes go on, %d copies are left, the gap is %d and the sender heard %d times", more, s.waiting("reviewer"), page.GapAt, s.stored(senderNotice, ""))
				}
			})
		}
	}
}

func zzPassAt(s *passScene, d time.Duration) {
	s.Helper()
	s.world.Pass(d)
	s.world.Seen("ses_a", "p")
	if err := s.engine.Pass(s.Context()); err != nil {
		s.Errorf("Pass = %v", err)
	}
}

func zzPage(s *passScene, a rolelease.Caller, held native.HeldRole) native.RoleCatchupAnswer {
	s.world.Seen(a.Session, "p")
	return s.engine.Page(s.Context(), a, native.RoleCatchupRequest{HeldRole: held})
}
