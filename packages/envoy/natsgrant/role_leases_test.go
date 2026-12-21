package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// The three role-lease keys, written by hand, and the roles bucket's barrier key, a key of
// another bucket that no role-lease deny names.
const (
	droppedRebuilt = "$KV.envoy_role_leases.dropped.rebuilt.>"
	leaseBarrier   = "$KV.envoy_role_leases.hold.barrier"
	accountsMoved  = "$KV.envoy_role_leases.accounts.moved"
	rolesBarrier   = "$KV.envoy_roles.hold.barrier"
)

// overlappedRoleLeaseKeys is each role-lease key, in RoleLeaseKeys' order, that some subject matches
// together with an entry of allow, by nats-server's relation (SubjectsCollide), or every key for
// an empty allow, which admits every subject.
func overlappedRoleLeaseKeys(allow []string) []string {
	var keys []string
	for _, key := range []string{droppedRebuilt, leaseBarrier, accountsMoved} {
		if len(allow) == 0 || slices.ContainsFunc(allow, func(entry string) bool { return natsserver.SubjectsCollide(entry, key) }) {
			keys = append(keys, key)
		}
	}
	return keys
}

// admittedRoleLeaseKeys is each role-lease key grant's publish rules admit: its allow overlaps the
// key and no deny entry covers the key whole (SubjectMatchesFilter), since a deny that refuses
// only part of the key leaves the rest of it admitted.
func admittedRoleLeaseKeys(grant natsgrant.Permissions) []string {
	return slices.DeleteFunc(overlappedRoleLeaseKeys(grant.Publish), func(key string) bool {
		return slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return natsserver.SubjectMatchesFilter(key, deny) })
	})
}

// insideRoleLeaseKeys is each role-lease key, in RoleLeaseKeys' order, that an entry of entries lies
// inside: every subject the entry matches, the key matches too (SubjectMatchesFilter). Such an
// entry of the held operator is a held row on that key.
func insideRoleLeaseKeys(entries []string) []string {
	var keys []string
	for _, key := range []string{droppedRebuilt, leaseBarrier, accountsMoved} {
		if slices.ContainsFunc(entries, func(entry string) bool { return natsserver.SubjectMatchesFilter(entry, key) }) {
			keys = append(keys, key)
		}
	}
	return keys
}

// The keys an accessor hands out are the three role-lease keys, in their order, and a caller that
// changes its list changes no other caller's.
func TestRoleLeaseKeysAreTheSpecsKeys(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{droppedRebuilt, leaseBarrier, accountsMoved}, natsgrant.RoleLeaseKeys())
	keys := natsgrant.RoleLeaseKeys()
	keys[1] = "changed"
	require.Equal(t, leaseBarrier, natsgrant.RoleLeaseKeys()[1], "RoleLeaseKeys hands out a list another caller changed")
}

// Allows that overlap the role-lease keys in each way a grant could name them: each key itself,
// one group's rebuilt key, every group's, the lease bucket, every bucket's barrier key, every key,
// and every subject. The first five lie inside a key; the last four are wider than any key.
var roleLeaseAllows = map[string]string{
	"dropped-rebuilt": droppedRebuilt,
	"one-group":       "$KV.envoy_role_leases.dropped.rebuilt.g1",
	"every-group":     "$KV.envoy_role_leases.dropped.rebuilt.*",
	"hold-barrier":    leaseBarrier,
	"accounts-moved":  accountsMoved,
	"lease-bucket":    "$KV.envoy_role_leases.>",
	"every-barrier":   "$KV.*.hold.barrier",
	"every-key":       "$KV.>",
	"every-subject":   ">",
}

// Every grant this package builds refuses each role-lease key its publish allow overlaps, by a
// deny of exactly that key, judged by the server's subject matcher. The held operator's grant
// under a hold is the one exception, entry by entry: an allow that lies inside a key is a held row
// on that key, which selects no deny of it, since the deny would override it. An allow wider than a
// key, the lease bucket's or every subject's, selects the key's deny under a hold too, beside a
// held row on that key as well; the operator's released and prepared grants, and a phase outside
// the three, take no exception.
func TestEveryBuiltGrantRefusesTheRoleLeaseKeys(t *testing.T) {
	t.Parallel()
	t.Run("census", func(t *testing.T) {
		t.Parallel()
		for name, grant := range grantTable(t) {
			admitted := admittedRoleLeaseKeys(grant)
			if heldOperator(name) {
				rows := insideRoleLeaseKeys(grant.Publish)
				for _, key := range rows {
					require.NotContains(t, grant.PublishDeny, key, "%s denies %s, which its held row lies inside", name, key)
				}
				admitted = slices.DeleteFunc(admitted, func(key string) bool { return slices.Contains(rows, key) })
			}
			require.Empty(t, admitted, "%s admits a role-lease key", name)
		}
	})
	for name, allow := range roleLeaseAllows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			overlapped := overlappedRoleLeaseKeys([]string{allow})
			require.NotEmpty(t, overlapped, "%s overlaps no role-lease key", allow)
			got := natsgrant.WithRoleLeaseKeyDeny(natsgrant.Permissions{Publish: []string{allow}, Subscribe: []string{"_INBOX.>"}, PublishDeny: []string{"notifications.dispatch.>"}})
			require.Equal(t, natsgrant.Permissions{
				Publish:     []string{allow},
				Subscribe:   []string{"_INBOX.>"},
				PublishDeny: append([]string{"notifications.dispatch.>"}, overlapped...),
			}, got, "WithRoleLeaseKeyDeny of an allow of %s", allow)
			if serverAllows([]string{allow}, rolesBarrier) {
				require.True(t, serverPublishes(got, rolesBarrier), "the deny of %s refuses another bucket's barrier key", allow)
			}
		})
	}
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld, "unknown"} {
		t.Run("operator-"+string(phase), func(t *testing.T) {
			t.Parallel()
			for name, allow := range roleLeaseAllows {
				t.Run(name, func(t *testing.T) {
					inside := insideRoleLeaseKeys([]string{allow})
					if phase != natsgrant.OperatorPhaseHeld {
						grant := natsgrant.OperatorGrant(phase, append(natsgrant.Operator(phase).Publish, allow))
						require.Empty(t, admittedRoleLeaseKeys(grant), "Operator(%s) with an allow of %s admits a role-lease key", phase, allow)
						return
					}
					if len(inside) == 0 {
						grant := natsgrant.OperatorGrant(phase, []string{allow})
						require.Subset(t, grant.PublishDeny, overlappedRoleLeaseKeys([]string{allow}), "Operator(held) with only %s, wider than any key, lacks a key's deny", allow)
						require.Empty(t, admittedRoleLeaseKeys(grant), "Operator(held) with only %s admits a role-lease key", allow)
						return
					}
					grant := natsgrant.OperatorGrant(phase, append(natsgrant.Operator(phase).Publish, allow))
					for _, key := range inside {
						require.NotContains(t, grant.PublishDeny, key, "Operator(held) denies %s, which its row %s lies inside", key, allow)
					}
					if !strings.ContainsAny(allow, "*>") {
						require.True(t, serverPublishes(grant, allow), "Operator(held) may not publish %s, which it allows", allow)
					}
				})
			}
			if phase == natsgrant.OperatorPhaseHeld {
				t.Run("held-row-and-broad", func(t *testing.T) {
					grant := natsgrant.OperatorGrant(phase, []string{accountsMoved, "$KV.envoy_role_leases.>"})
					require.Subset(t, grant.PublishDeny, natsgrant.RoleLeaseKeys(), "Operator(held) with a held row on %s beside the lease bucket's entry, which is no held row, lacks a key's deny", accountsMoved)
				})
				t.Run("held-broad-beside-row", func(t *testing.T) {
					grant := natsgrant.OperatorGrant(phase, append(natsgrant.Operator(phase).Publish, "$KV.envoy_role_leases.>"))
					require.Subset(t, grant.PublishDeny, natsgrant.RoleLeaseKeys(), "Operator(held) beside the lease bucket's entry, which is no held row, lacks a key's deny")
				})
			}
		})
	}
	t.Run("unrelated", func(t *testing.T) {
		t.Parallel()
		for _, allow := range []string{rolesBarrier, "$KV.envoy_role_leases_other.hold.barrier", "$KV.envoy_role_leases.hold.barrier.g1", "$KV.envoy_role_leases.dropped", "$KV.envoy_role_leases.leases.>"} {
			require.Empty(t, overlappedRoleLeaseKeys([]string{allow}), "%s overlaps a role-lease key", allow)
			given := natsgrant.Permissions{Publish: []string{allow}, Subscribe: []string{"_INBOX.>"}}
			require.Equal(t, given, natsgrant.WithRoleLeaseKeyDeny(given), "WithRoleLeaseKeyDeny changed a grant of %s", allow)
		}
	})
}

// The rule adds each missing deny once and keeps every entry a grant has, so a grant it already
// went through comes back unchanged, and the grant it was given is not changed.
func TestRoleLeaseKeyDenyIsIdempotent(t *testing.T) {
	t.Parallel()
	given := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>"}, PublishDeny: []string{"notifications.dispatch.>", leaseBarrier}}
	once := natsgrant.WithRoleLeaseKeyDeny(given)
	require.Equal(t, []string{"notifications.dispatch.>", leaseBarrier, droppedRebuilt, accountsMoved}, once.PublishDeny)
	require.Equal(t, []string{"notifications.dispatch.>", leaseBarrier}, given.PublishDeny, "the rule changed the grant it was given")
	require.Equal(t, once, natsgrant.WithRoleLeaseKeyDeny(once))
}
