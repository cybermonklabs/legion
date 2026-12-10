package store

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
)

// Every call of a copy's local results in this package has its row in the table "The callers of a
// copy's local results": whether it can carry a result for a key the copy holds no entry for, and
// the forced-order row that proves such a result at or below the revision the copy is complete
// through changes nothing. A read of the fence carries none: the reads beside a held key's write,
// and the role copy's check, which reads the revision the copy holds of each role it compares and
// of each entry a record or a release removes while it compares (checkRoleCopy).
func TestEveryLocalResultOfACopyIsHeldToTheForgottenKeyRule(t *testing.T) {
	const (
		put   = "kvwatch.TestAPutBelowTheCompleteThroughRevisionForAForgottenKeyStoresNothing"
		apply = "kvwatch.TestAnApplyBelowTheCompleteThroughRevisionForAForgottenKeyStoresNothing"
		evict = "kvwatch.TestAnEvictBelowTheCompleteThroughRevisionForAForgottenKeySetsNoFence"
	)
	kvwatchtest.RequireLocalResultRows(t, "github.com/sjawhar/envoy/internal/store", []kvwatchtest.LocalResultRow{
		{Call: kvwatchtest.LocalResult{File: "interest_reads.go", Function: "Registry.readInterest", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "interest_reads.go", Function: "Registry.readInterest", Method: "Put"}, Carries: true, Proof: put},
		{Call: kvwatchtest.LocalResult{File: "interest_writes.go", Function: "Registry.deleteInterest", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "interest_writes.go", Function: "Registry.reconcileDeleted", Method: "Apply"}, Carries: true, Proof: apply},
		{Call: kvwatchtest.LocalResult{File: "interest_writes.go", Function: "Registry.reconcileDeleted", Method: "Evict"}, Carries: true, Proof: evict},
		{Call: kvwatchtest.LocalResult{File: "interest_writes.go", Function: "Registry.reconcileDeleted", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "interest_writes.go", Function: "Registry.recordInterest", Method: "Put"}, Carries: true, Proof: put},
		{Call: kvwatchtest.LocalResult{File: "interest_writes.go", Function: "Registry.removeInterestTopics", Method: "Put"}, Carries: true, Proof: put},
		{Call: kvwatchtest.LocalResult{File: "reaper.go", Function: "Registry.reapInterest", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "role_claim_repair.go", Function: "Registry.roleCopyDiffersLocked", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "roles.go", Function: "Registry.forgetRoleHolder", Method: "Evict"}, Carries: true,
			Proof: "TestADelayedReleaseResultBelowAForgottenMarkerSetsNoFence"},
		{Call: kvwatchtest.LocalResult{File: "roles.go", Function: "Registry.forgetRoleHolder", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "roles.go", Function: "Registry.setOwnRoleHolder", Method: "Put"}, Carries: true,
			Proof: "TestADelayedClaimResultBelowAForgottenMarkerDoesNotRestoreItsHolder"},
		{Call: kvwatchtest.LocalResult{File: "roles.go", Function: "roleCache.Apply", Method: "FenceFor"}},
	}, reflect.TypeFor[*kvchunk.Chunks]())
}

// forgottenRole waits until the role claim view holds no claim of role and no fence for it, and
// the copy is complete through deleted, the revision of the delete marker that removed it: the
// watcher delivered that marker and the copy forgot the key's fence (kvwatch.Copy.CleanupFences).
// It returns the epoch the view reads in and how many keys its fence holds.
func forgottenRole(t *testing.T, reg *Registry, role string, deleted uint64) (epoch uint64, fences int) {
	t.Helper()
	_, epoch = reg.roleWatcher.Handle()
	waitFor(t, 10*time.Second, func() bool {
		reg.holdersMu.RLock()
		defer reg.holdersMu.RUnlock()
		_, held := reg.roleHolders.Get(role)
		fences = reg.roleHolders.FenceLen()
		return !held && reg.roleHolders.FenceFor(epoch, role) == 0 && reg.roleWatcher.ReadPoint().Through >= deleted
	})
	return epoch, fences
}

// A claim's write result delayed past the release of the claim does not restore its holder. The
// claim lands at R and the copy takes it; the claim is deleted at R+1 and the copy, complete
// through R+1, forgets the key. The claim's own result at R then reaches the view through
// setOwnRoleHolder: the copy is complete through a later record of the key, so the result is
// Fenced, and the view names no holder and holds no fence for the role.
func TestADelayedClaimResultBelowAForgottenMarkerDoesNotRestoreItsHolder(t *testing.T) {
	const role, holder = "planner", "ses_delayed_claim"
	rig := newRepairRig(t, nil)
	claimed := putRoleClaim(t, rig.roles, role, holder)
	waitFor(t, 10*time.Second, func() bool { return holderOf(rig.reg, role) == holder })
	if err := rig.roles.Delete(role); err != nil {
		t.Fatalf("delete the claim of %s: %v", role, err)
	}
	epoch, _ := forgottenRole(t, rig.reg, role, claimed+1)

	rig.reg.setOwnRoleHolder(role, holder, claimed, epoch)
	if got := holderOf(rig.reg, role); got != "" {
		t.Fatalf("after the claim's delayed result at %d the view names %q the holder of %s, want none: the copy is complete through its delete at %d",
			claimed, got, role, claimed+1)
	}
	if got := heldRoles(t, rig.reg, holder); len(got) != 0 {
		t.Fatalf("after the claim's delayed result RolesHeldBy(%s) = %v, want nothing", holder, got)
	}
	rig.reg.holdersMu.RLock()
	fence := rig.reg.roleHolders.FenceFor(epoch, role)
	rig.reg.holdersMu.RUnlock()
	if fence != 0 {
		t.Fatalf("after the claim's delayed result the fence holds %d for %s, want nothing", fence, role)
	}
}

// A release's delete result delayed past the copy's own delivery of that delete sets no fence. The
// claim lands at R and is deleted at R+1; the copy delivers the marker, is complete through R+1 and
// forgets the key. The release's result then reaches the view through forgetRoleHolder, which
// fences one past the revision deleted, R+1: at the revision the copy is complete through, for a
// key it forgot, it is Fenced, and the fence stays as it was. A claim written after it still
// reaches the view.
func TestADelayedReleaseResultBelowAForgottenMarkerSetsNoFence(t *testing.T) {
	const role, holder, next = "reviewer", "ses_released", "ses_next_claim"
	rig := newRepairRig(t, nil)
	claimed := putRoleClaim(t, rig.roles, role, holder)
	waitFor(t, 10*time.Second, func() bool { return holderOf(rig.reg, role) == holder })
	if err := rig.roles.Delete(role); err != nil {
		t.Fatalf("delete the claim of %s: %v", role, err)
	}
	epoch, fences := forgottenRole(t, rig.reg, role, claimed+1)

	rig.reg.forgetRoleHolder(role, claimed, epoch)
	rig.reg.holdersMu.RLock()
	fence, after := rig.reg.roleHolders.FenceFor(epoch, role), rig.reg.roleHolders.FenceLen()
	rig.reg.holdersMu.RUnlock()
	if fence != 0 || after != fences {
		t.Fatalf("after the release's delayed result the fence holds %d for %s and %d keys, want nothing for it and %d keys",
			fence, role, after, fences)
	}
	putRoleClaim(t, rig.roles, role, next)
	waitFor(t, 10*time.Second, func() bool { return holderOf(rig.reg, role) == next })
}
