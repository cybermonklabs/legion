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
	require.ElementsMatch(t, []string{"ENVOY_MAILBOXES", "KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_session_records"}, onNativeServers(t, streams))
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

func TestTheKeptNoticesStandBesideTheLog(t *testing.T) {
	t.Parallel()
	servers, err := topology.ServersOf("ENVOY_KEPT_NOTICES")
	require.NoError(t, err)
	require.Equal(t, topology.LogServers, servers)
}

func TestTheLastSeenBucketStandsBesideTheLog(t *testing.T) {
	t.Parallel()
	servers, err := topology.ServersOf("KV_envoy_last_seen")
	require.NoError(t, err)
	require.Equal(t, topology.LogServers, servers)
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
