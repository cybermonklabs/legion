package roleservice_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// A key that stays until the next pass would give the role back to the suspended session if the leases are
// lost before that.
func TestTheKeyOfASuspendedRoleGoesWithItsHolder(t *testing.T) {
	for _, row := range []struct {
		what string
		act  func(s *scene) any
		want string
	}{
		{"another session's hard claim", func(s *scene) any { return s.claim(agent(sessionB), native.RoleClaimModeHard, "") }, "held"},
		{"its release", func(s *scene) any { return s.release(agent(sessionS), native.RoleReleaseModeRelease) }, "done"},
	} {
		s := plainScene(t)
		s.holds(agent(sessionS))
		s.suspend(agent(sessionS))
		if got := resultOf(row.act(s)); got != row.want || keyStands(t, s.world) {
			t.Errorf("%s = %s, want %s; and the key of the suspended session stands: %t", row.what, got, row.want, keyStands(t, s.world))
		}
	}
}

func TestNothingIsDecidedOnARecordThatCannotBeDecoded(t *testing.T) {
	for key, bucketOf := range map[string]func(*storetest.World) *storetest.Bucket{
		suspendedKey:       func(w *storetest.World) *storetest.Bucket { return &w.Links },
		"ACME.reviewer":    func(w *storetest.World) *storetest.Bucket { return &w.Leases },
		"link.ses_a.ses_b": func(w *storetest.World) *storetest.Bucket { return &w.Links },
	} {
		s := plainScene(t)
		s.holds(agent(sessionB))
		bucket := bucketOf(s.world)
		put(t, bucket, key, "{}")
		got := s.claim(agent(sessionA), native.RoleClaimModeHard, sessionB)
		if left := string(record(t, bucket, key).Value); got.Result != native.RoleClaimResultUnavailable || left != "{}" {
			t.Errorf("a claim beside a record at %s that cannot be decoded = %+v, and leaves %s", key, got, left)
		}
	}
}

func TestAClaimNotesTheOwnerOfItsSession(t *testing.T) {
	s := plainScene(t)
	for _, owner := range []string{"owner-1", "owner-2"} {
		by := agent(sessionA)
		by.Owner = owner
		s.holds(by)
		if got := holderOf(t, s.world).Owner; got != owner {
			t.Errorf("after a claim from %s the lease names %q", owner, got)
		}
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
