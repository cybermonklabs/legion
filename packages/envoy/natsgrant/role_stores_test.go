package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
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
// other caller's. Every grant of the operator deletes each of the nine, a phase outside the three
// included, and no other grant this package builds deletes one, judged by nats-server's matcher.
func TestOnlyTheOperatorDeletesTheRoleServicesStores(t *testing.T) {
	t.Parallel()
	stores := natsgrant.RoleServiceStores()
	require.Equal(t, roleServiceStores, stores)
	stores[0] = "changed"
	require.Equal(t, roleServiceStores, natsgrant.RoleServiceStores(), "RoleServiceStores hands out a list another caller changed")
	grants := grantTable(t)
	grants["Operator(paused)"] = natsgrant.Operator("paused")
	for name, grant := range grants {
		for _, row := range roleServiceStoreDeletes() {
			require.Equal(t, strings.HasPrefix(name, "Operator"), serverPublishes(grant, row), "%s may publish %s", name, row)
		}
	}
}
