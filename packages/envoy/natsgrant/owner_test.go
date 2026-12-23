package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"
)

func TestOwnerGrantAllowsOnlyItsWakeAndMarkCalls(t *testing.T) {
	t.Parallel()

	grants := grantTable(t)
	mutations := []string{
		"$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.ownerwake-theorem-session",
		"$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS.ownerwake-theorem-session",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.ownerwake-theorem-session",
	}
	admittedMutation := func(publish []string) string {
		for _, entry := range publish {
			for _, subject := range mutations {
				if server.SubjectsCollide(strings.Fields(entry)[0], subject) {
					return subject
				}
			}
		}
		return ""
	}
	require.Contains(t, grants, "Listener(example-hub)")
	require.NotEmpty(t, admittedMutation(grants["Listener(example-hub)"].Publish), "control: the listener's wildcard grant must trip the owner check")

	require.Contains(t, grants, "Owner()", "the grant census does not enumerate the owner kind")
	owner := grants["Owner()"]
	require.Empty(t, admittedMutation(owner.Publish), "the owner must not pause, reset or delete its durable")
	require.ElementsMatch(t, []string{
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ownerwake-theorem-session.notifications.envoy.ownerwake.theorem-session",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ownerwake-theorem-session",
		"$JS.ACK.ENVOY_NOTIFICATIONS.ownerwake-theorem-session.>",
		"$JS.ACK._.*.ENVOY_NOTIFICATIONS.ownerwake-theorem-session.>",
		"notifications.envoy.mark.owner.theorem-session.*",
		"$KV.envoy_session_ends.end.theorem-session.*",
	}, owner.Publish)
	require.Equal(t, []string{"_INBOX_envoy.owner.theorem-session.>"}, owner.Subscribe)
}
