package roleservice_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
		suspendedKey:    func(w *storetest.World) *storetest.Bucket { return &w.Links },
		"ACME.reviewer": func(w *storetest.World) *storetest.Bucket { return &w.Leases },
	} {
		s := plainScene(t)
		bucket := bucketOf(s.world)
		put(t, bucket, key, "{}")
		got := s.claim(agent(sessionA), native.RoleClaimModeHard, "")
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
