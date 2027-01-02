package roleservice_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestNothingIsDecidedOnARecordThatCannotBeDecoded(t *testing.T) {
	s := plainScene(t)
	put(t, &s.world.Leases, "ACME.reviewer", "{}")
	got := s.claim(agent(sessionA), native.RoleClaimModeHard, "")
	if left := string(record(t, &s.world.Leases, "ACME.reviewer").Value); got.Result != native.RoleClaimResultUnavailable || left != "{}" {
		t.Errorf("a claim beside a lease that cannot be decoded = %+v, and leaves %s", got, left)
	}
}

func (s *scene) replica(wrong time.Duration) *roleservice.Engine {
	return roleservice.New(s.world.Stores(), roleservice.Options{
		Now: func() time.Time { return s.world.Now().Add(wrong) }, Logger: slog.New(slog.DiscardHandler), Signals: roleservice.NewSignals(metrics.New()),
	})
}

func (s *scene) notesALoss() {
	group := roleservice.Group{Side: roleservice.SideService, LeasesLostAt: s.world.Now()}
	s.world.Serve(roleservice.Groups{Small: group, Rest: group})
}

func (s *scene) claimsUntilAnswered(by rolelease.Caller, mode string) uint64 {
	s.Helper()
	for range 12 {
		got := s.claim(by, mode, "")
		if got.Result == native.RoleClaimResultHeld {
			return got.HolderEpoch
		}
		s.world.Pass(time.Duration(got.RetryAfterMs) * time.Millisecond)
	}
	s.Fatalf("%s claims for a minute and does not get the role", by.Session)
	return 0
}

func TestAnEpochAfterALossOfTheLeasesIsAboveEachOldOne(t *testing.T) {
	for _, mode := range []string{native.RoleClaimModeSoft, native.RoleClaimModeHard} {
		s := plainScene(t)
		s.engine = s.replica(9 * time.Second)
		old := s.claimsUntilAnswered(agent(sessionA), mode)
		s.world.Leases.Lose()
		s.notesALoss()
		s.engine = s.replica(-9 * time.Second)
		if next := s.claimsUntilAnswered(agent(sessionA), mode); next <= old {
			t.Errorf("a %s claim after the loss gives epoch %d, and the one before it gave %d", mode, next, old)
		}
	}
}

// A replica goes by the group's record for 10 seconds, so it can miss the note of a loss. Its epoch is then
// below an old one. No code can help it, so the guide waits 30 seconds before it makes the bucket again.
func TestOnlyAWaitBeforeTheNewBucketHelpsAReplicaThatMissedTheNote(t *testing.T) {
	for wait, isHigher := range map[time.Duration]bool{0: false, 30 * time.Second: true} {
		s := plainScene(t)
		ahead, behind := s.replica(9*time.Second), s.replica(-9*time.Second)
		s.engine = behind
		s.page(agent(sessionA), 0)
		s.world.Pass(time.Second)
		s.engine = ahead
		old := s.claimsUntilAnswered(agent(sessionA), native.RoleClaimModeSoft)
		s.notesALoss()
		s.world.Pass(wait)
		s.world.Leases.Lose()
		s.engine = behind
		if next := s.claimsUntilAnswered(agent(sessionA), native.RoleClaimModeSoft); next > old != isHigher {
			t.Errorf("%v after the note the bucket is made again: the new epoch is %d and the old one %d, want a higher one: %t", wait, next, old, isHigher)
		}
	}
}
