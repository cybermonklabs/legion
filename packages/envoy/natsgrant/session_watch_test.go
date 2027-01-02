package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// If this test fails because it is brittle, delete it.
func TestSessionWatchHoldsItsDurableAndThePrivateProjectsLookupAlone(t *testing.T) {
	require.Equal(t, "_INBOX_envoy._session_watch", natsgrant.SessionWatchInbox)
	require.Equal(t, "theorem-session-watch-wake", natsgrant.SessionWatchDurable)
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake.notifications.legion.wake",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.theorem-session-watch-wake",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.theorem-session-watch-wake",
			"$JS.ACK.ENVOY_NOTIFICATIONS.theorem-session-watch-wake.>",
			"$JS.API.STREAM.INFO.KV_envoy_private_projects",
			"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
		},
		Subscribe: []string{"_INBOX_envoy._session_watch.>"},
	}, natsgrant.SessionWatch())
}

func sessionWatchForbidden() []string {
	const durable = "ENVOY_NOTIFICATIONS.theorem-session-watch-wake"
	return []string{
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-hub-a.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-ses_a.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake-2.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.CREATE." + durable,
		"$JS.API.CONSUMER.CREATE." + durable + ".*",
		"$JS.API.CONSUMER.CREATE." + durable + ".notifications.legion.*.wake",
		"$JS.API.CONSUMER.CREATE." + durable + ".notifications.legion.wake.>",
		"$JS.API.CONSUMER.CREATE." + durable + ".notifications.dispatch.>",
		"$JS.API.CONSUMER.CREATE." + durable + ".private.>",
		"$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.>",
		"$JS.API.CONSUMER.DELETE." + durable,
		"$JS.API.CONSUMER.PAUSE." + durable,
		"$JS.API.CONSUMER.RESET." + durable,
		"$JS.API.CONSUMER.UNPIN." + durable,
		"$JS.API.CONSUMER.LEADER.STEPDOWN." + durable,
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake",
		"$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		"$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.CREATE.*",
		"$JS.API.STREAM.UPDATE.*",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.STREAM.PURGE.*",
		"$JS.API.STREAM.MSG.DELETE.*",
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.LIST",
		"$JS.API.INFO",
		"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.>",
		"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects",
		"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>",
		"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_private_projects.>",
		"$JS.FC.KV_envoy_private_projects.>",
		"$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake.>",
		"notifications.>",
		"private.>",
		"$KV.>",
	}
}

func TestSessionWatchPublishesNothingPastItsDurableAndThePrivateProjectsLookup(t *testing.T) {
	forbidden := sessionWatchForbidden()
	require.NotEmpty(t, natsgrant.SessionWatch().Publish, "SessionWatch() publishes nothing, so no entry can collide")
	require.Empty(t, collisions(natsgrant.SessionWatch(), forbidden), "SessionWatch() publishes a subject past its own durable and the private projects lookup")
	requireTheWholeJetStreamAPICollides(t, forbidden)
	for _, row := range []struct {
		name, from, to string
	}{
		{"a wildcard consumer name", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake.notifications.legion.wake", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*.notifications.legion.wake"},
		{"a > filter", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake.notifications.legion.wake", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake.>"},
		{"the unfiltered create", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake.notifications.legion.wake", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake"},
		{"a pull of any consumer", "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.theorem-session-watch-wake", "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.*"},
		{"a write of the private projects bucket", "$JS.API.STREAM.MSG.GET.KV_envoy_private_projects", "$KV.envoy_private_projects.>"},
		{"a consumer of the private projects bucket", "$JS.API.STREAM.MSG.GET.KV_envoy_private_projects", "$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.>"},
		{"a direct get of the private projects bucket", "$JS.API.STREAM.MSG.GET.KV_envoy_private_projects", "$JS.API.DIRECT.GET.KV_envoy_private_projects"},
	} {
		t.Run("control: "+row.name, func(t *testing.T) {
			widened := natsgrant.SessionWatch()
			index := slices.Index(widened.Publish, row.from)
			require.GreaterOrEqual(t, index, 0, "%s", row.from)
			widened.Publish = slices.Clone(widened.Publish)
			widened.Publish[index] = row.to
			require.NotEmpty(t, collisions(widened, forbidden), "a grant widened to %s collides with nothing", row.to)
		})
	}
	t.Run("control: a publish on the shared wake subject", func(t *testing.T) {
		widened := natsgrant.SessionWatch()
		widened.Publish = append(slices.Clone(widened.Publish), "notifications.legion.wake")
		require.Equal(t, []string{"notifications.legion.wake collides with notifications.>"}, collisions(widened, forbidden))
	})
}

// If this test fails because it is brittle, delete it.
func TestSessionWatchSubscribesOnlyItsOwnInbox(t *testing.T) {
	for _, row := range []struct {
		name, subscription string
		admitted           bool
	}{
		{"the watch's own inbox", "_INBOX_envoy._session_watch.Fq3kZ.*", true},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"a token under the reply root", "_INBOX_envoy.x.*", false},
		{"an inbox that only starts with the watch's", "_INBOX_envoy._session_watch2.x", false},
		{"the shared wake subject", "notifications.legion.wake", false},
		{"every notification", "notifications.>", false},
		{"the private projects bucket's records", "$KV.envoy_private_projects.>", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.SessionWatch(), row.subscription),
				"SessionWatch() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of nats.go's inbox admits its row", func(t *testing.T) {
		require.True(t, subscribes(t, natsgrant.Daemon(), "_INBOX.Fq3kZ.*"))
	})
}
