package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
)

// RoleLeaseKeys are the three keys of the role service's lease bucket that only the held operator
// writes, under a hold: bus.RoleLeaseDroppedRebuiltKeys, bus.RoleLeaseHoldBarrierKey and
// bus.RoleLeaseAccountsMovedKey, in that order. Each call returns a list of its own.
func RoleLeaseKeys() []string {
	return []string{bus.RoleLeaseDroppedRebuiltKeys, bus.RoleLeaseHoldBarrierKey, bus.RoleLeaseAccountsMovedKey}
}

// built is p under the two deny rules every grant this package builds goes through: the
// flow-control forms' (WithFlowControlDeny) and the role-lease keys' (WithRoleLeaseKeyDeny). The
// held operator's grant takes the second with its exception (operatorGrant).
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

// withRoleLeaseKeyDeny is WithRoleLeaseKeyDeny leaving out each key that an entry of held lies
// inside, which SubjectsMeet answers with the entry unchanged: the held operator's row on that key,
// which the key's deny would override. An entry of held that is wider than a key, the lease
// bucket's, $KV.*.hold.barrier, $KV.> or >, is no row on it and leaves its deny in place.
func withRoleLeaseKeyDeny(p Permissions, held []string) Permissions {
	var missing []string
	for _, key := range RoleLeaseKeys() {
		overlaps := func(entry string) bool { return SubjectsOverlap(entry, key) }
		inside := func(entry string) bool {
			meet, _ := SubjectsMeet(entry, key)
			return meet == entry
		}
		if slices.ContainsFunc(held, inside) || slices.Contains(p.PublishDeny, key) {
			continue
		}
		if len(p.Publish) == 0 || slices.ContainsFunc(p.Publish, overlaps) {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		p.PublishDeny = slices.Concat(p.PublishDeny, missing)
	}
	return p
}
