package topology_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

func onNativeServers(t *testing.T, streams []string) []string {
	t.Helper()
	var native []string
	for _, stream := range streams {
		servers, err := topology.ServersOf(stream)
		require.NoError(t, err)
		if servers == topology.NativeServers {
			native = append(native, stream)
		}
	}
	slices.Sort(native)
	return slices.Compact(native)
}

func TestEachDeclaredStoreHasItsServers(t *testing.T) {
	t.Parallel()
	var streams []string
	for _, store := range topology.Declared() {
		streams = append(streams, store.Name())
	}
	require.ElementsMatch(t, []string{
		"ENVOY_MAILBOXES", "ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3",
		"KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_role_leases", "KV_envoy_role_outcomes", "KV_envoy_role_succession", "KV_envoy_session_records",
	}, onNativeServers(t, streams))
}

func TestOnlyTheRoleGroupsOfTheRoleServiceStandBesideTheLog(t *testing.T) {
	t.Parallel()
	var beside []string
	for _, stream := range natsgrant.RoleServiceStores() {
		servers, err := topology.ServersOf(stream)
		require.NoError(t, err)
		if servers == topology.LogServers {
			beside = append(beside, stream)
		}
	}
	require.Equal(t, []string{"KV_envoy_role_groups", "KV_envoy_role_groups_copy"}, beside)
}

func TestEachStreamOfTheReadServicesGrantHasItsServers(t *testing.T) {
	t.Parallel()
	inputs, err := natslayout.TopologyInputs(nil)
	require.NoError(t, err)
	var streams []string
	for _, call := range inputs.CatchupStorageCalls {
		streams = append(streams, call.Target)
	}
	require.Equal(t, []string{"ENVOY_MAILBOXES", "KV_envoy_fanout", "KV_envoy_session_records"}, onNativeServers(t, streams))
}

func TestTheNewStoresStandBesideTheLog(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{topology.ControllerFeedReceiptsStream, topology.KeptNoticesStream} {
		servers, err := topology.ServersOf(stream)
		require.NoError(t, err, stream)
		require.Equal(t, topology.LogServers, servers, stream)
	}
}

func TestEachStreamThatFanoutReadsHasItsServers(t *testing.T) {
	t.Parallel()
	var streams []string
	for _, call := range natsgrant.Fanout().Publish {
		if stream, isRead := strings.CutPrefix(call, "$JS.API.STREAM.MSG.GET."); isRead {
			streams = append(streams, stream)
		}
	}
	require.Equal(t, []string{"ENVOY_MAILBOXES", "KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_session_records"}, onNativeServers(t, streams))
}

func TestAStreamWithoutNamedServersIsRefused(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{"", "envoy_presence", "ENVOY_ROLE_MAILBOXES"} {
		_, err := topology.ServersOf(stream)
		require.Error(t, err, stream)
	}
}
