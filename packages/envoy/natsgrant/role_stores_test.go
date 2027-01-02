package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

var roleServiceStores = []string{
	"KV_envoy_role_groups", "KV_envoy_role_groups_copy", "KV_envoy_role_leases", "KV_envoy_role_outcomes", "KV_envoy_role_succession",
	"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3",
}

func roleServiceStoreDeletes() []string {
	var deletes []string
	for _, store := range roleServiceStores {
		deletes = append(deletes, "$JS.API.STREAM.DELETE."+store)
	}
	return deletes
}

// The list hands out the nine names and nothing else, and a caller that changes its list changes no
// other caller's. Operator deletes each of the nine in each of the three phases, and so does
// OperatorHeldIn. No other grant this package builds deletes one, the operator's in a phase outside
// the three and in CLIENTS under a hold (HeldClientsOperator) included, judged by nats-server's
// matcher.
func TestOnlyTheOperatorDeletesTheRoleServicesStores(t *testing.T) {
	t.Parallel()
	stores := natsgrant.RoleServiceStores()
	require.Equal(t, roleServiceStores, stores)
	stores[0] = "changed"
	require.Equal(t, roleServiceStores, natsgrant.RoleServiceStores(), "RoleServiceStores hands out a list another caller changed")
	grants := grantTable(t)
	grants["paused operator"] = natsgrant.Operator("paused")
	for name, grant := range grants {
		for _, row := range roleServiceStoreDeletes() {
			require.Equal(t, strings.HasPrefix(name, "Operator"), serverPublishes(grant, row), "%s may publish %s", name, row)
		}
	}
}
