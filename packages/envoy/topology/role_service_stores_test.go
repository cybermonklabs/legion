package topology_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/topology"
)

func TestTheStreamsOfTheRoleServicesRecords(t *testing.T) {
	require.Equal(t, []string{
		"KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_role_groups", "KV_envoy_role_groups_copy", "KV_envoy_role_outcomes",
		"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3",
	}, topology.RoleServiceStreams())
}
