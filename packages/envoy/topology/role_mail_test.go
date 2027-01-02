package topology_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// Mail that waits is found only while each role stays where it is. So these numbers never change.
func TestARolesMailStaysInItsStream(t *testing.T) {
	for _, row := range []struct {
		project, role string
		number        topology.RoleMailStream
	}{
		{"ACME", "running", 0},
		{"ACME", "stopped", 1},
		{"_", "reviewer", 1},
		{"ACME", "reviewer", 2},
		{"INFRA", "legion-infra-infra-8535-architect", 2},
		{"ACME", "asleep", 3},
	} {
		require.Equal(t, row.number, topology.RoleMailStreamOf(row.project, row.role), "%s.%s", row.project, row.role)
	}
	require.EqualValues(t, 4, topology.RoleMailStreams)
	last := topology.RoleMailStream(3)
	require.Equal(t, "ENVOY_ROLE_MAILBOXES_3", last.Name())
	require.Equal(t, "notifications.envoy.mailbox.role.3.", last.Prefix())
	require.Equal(t, "notifications.envoy.mailbox.role.3.hold.barrier", last.HoldBarrier())
	require.Equal(t, map[string]string{"envoy_role_mail_number": "3", "envoy_role_mail_count": "4"}, last.Metadata())
}
