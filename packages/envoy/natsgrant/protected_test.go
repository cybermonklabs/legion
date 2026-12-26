package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestProtectedConsumerOwnersKeepOnlyTheirCalls(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"listener-a", "listener-b"})
	require.NoError(t, err)
	listener := pc.Deny(natsgrant.Listener("listener-a"), natsgrant.SessionListenerOwner("listener-a"))
	require.True(t, rolePublishes(listener, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-listener-a"))
	require.False(t, rolePublishes(listener, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-listener-b"))
	require.False(t, rolePublishes(listener, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-events"))
	daemon := pc.Deny(natsgrant.Daemon(), natsgrant.DaemonOwner())
	require.True(t, rolePublishes(daemon, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-INFRA-dispatch"))
	require.False(t, rolePublishes(daemon, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events"))
	dispatch := pc.Deny(natsgrant.Dispatch("listener-a"), natsgrant.DispatchOwner("listener-a"))
	require.True(t, rolePublishes(dispatch, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events"))
	require.False(t, rolePublishes(dispatch, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.dispatch-ci"))
	for _, invalid := range []struct { projects, machines []string }{
		{nil, []string{"listener-a"}},
		{[]string{"infra"}, []string{"listener-a"}},
		{[]string{"INFRA", "INFRA"}, []string{"listener-a"}},
		{[]string{"INFRA"}, []string{"listener-*"}},
		{[]string{"INFRA"}, []string{"listener-a", "listener-a"}},
	} {
		_, err := natsgrant.NewProtectedConsumers(invalid.projects, invalid.machines)
		require.Error(t, err)
	}
}
