package natsgrant

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

// RoleLeaseKeys are the three keys of the role service's lease bucket that only the held operator
// writes, under a hold: bus.RoleLeaseDroppedRebuiltKeys, bus.RoleLeaseHoldBarrierKey and
// bus.RoleLeaseAccountsMovedKey, in that order. Each call returns a list of its own.
func RoleLeaseKeys() []string {
	return []string{bus.RoleLeaseDroppedRebuiltKeys, bus.RoleLeaseHoldBarrierKey, bus.RoleLeaseAccountsMovedKey}
}

func built(p Permissions) Permissions {
	return WithRoleLeaseKeyDeny(WithFlowControlDeny(p))
}

// WithRoleLeaseKeyDeny is p with a deny of each role-lease key (RoleLeaseKeys) that its publish
// allow overlaps (SubjectsOverlap), or of every key when the allow is empty, which allows every
// subject, added after the entries it holds; otherwise it is p unchanged. Each deny is the key
// itself, so the hold-barrier key is refused as this bucket's literal key, and no other bucket's
// barrier key is refused with it. It adds each key once and keeps every entry p holds, so a grant
// a derived builder sends through it again comes back as it was, and it returns a deny list of its
// own, so p's is never changed.
func WithRoleLeaseKeyDeny(p Permissions) Permissions {
	return withRoleLeaseKeyDeny(p, nil)
}

func withRoleLeaseKeyDeny(p Permissions, held []string) Permissions {
	var missing []string
	for _, key := range RoleLeaseKeys() {
		excepted := slices.Contains(held, key)
		selects := func(entry string) bool {
			if !SubjectsOverlap(entry, key) {
				return false
			}
			return !excepted || !insideKey(entry, key)
		}
		if slices.Contains(p.PublishDeny, key) {
			continue
		}
		if len(p.Publish) == 0 || slices.ContainsFunc(p.Publish, selects) {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		p.PublishDeny = slices.Concat(p.PublishDeny, missing)
	}
	return p
}

func insideKey(entry, key string) bool {
	meet, _ := SubjectsMeet(entry, key)
	return meet == entry
}
