package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// ClickHouse's grant is exactly the info, pull and acknowledgements of its two durables, which are
// the subjects its reader, Redpanda Connect, sends (the identity rig reads them from the servers'
// trace logs), and the reply inboxes its client subscribes. An entry beyond this list, or one
// missing from it, fails here.
// If this test fails because it is brittle, delete it.
func TestClickHouseGrantIsItsDurablesAlone(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.clickhouse-notifications",
			"$JS.ACK.ENVOY_NOTIFICATIONS.clickhouse-notifications.>",
			"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_EVENTS.clickhouse-ci",
			"$JS.ACK.ENVOY_CI_EVENTS.clickhouse-ci.>",
		},
		Subscribe: []string{"_INBOX.>"},
	}, natsgrant.ClickHouse())
}

// If this test fails because it is brittle, delete it.
func TestClickHouseStagingGrantIsItsDurablesAlone(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications-staging",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.clickhouse-notifications-staging",
			"$JS.ACK.ENVOY_NOTIFICATIONS.clickhouse-notifications-staging.>",
			"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci-staging",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_EVENTS.clickhouse-ci-staging",
			"$JS.ACK.ENVOY_CI_EVENTS.clickhouse-ci-staging.>",
		},
		Subscribe: []string{"_INBOX.>"},
	}, natsgrant.ClickHouseStaging())
}

// If this test fails because it is brittle, delete it.
func TestClickHouseStagingConsumersGrantMakesTheStagingDurablesAlone(t *testing.T) {
	t.Parallel()
	require.Equal(t, "_INBOX_envoy._clickhouse_staging_consumers", natsgrant.ClickHouseStagingConsumersInbox)
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications-staging",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications-staging",
			"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.clickhouse-notifications-staging",
			"$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci-staging",
			"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci-staging",
			"$JS.API.CONSUMER.DELETE.ENVOY_CI_EVENTS.clickhouse-ci-staging",
		},
		Subscribe: []string{"_INBOX_envoy._clickhouse_staging_consumers.>"},
	}, natsgrant.ClickHouseStagingConsumers())
}

func TestNoClickHouseGrantReachesTheOtherStoresDurables(t *testing.T) {
	t.Parallel()
	production := []string{"ENVOY_NOTIFICATIONS.clickhouse-notifications", "ENVOY_CI_EVENTS.clickhouse-ci"}
	staging := []string{"ENVOY_NOTIFICATIONS.clickhouse-notifications-staging", "ENVOY_CI_EVENTS.clickhouse-ci-staging"}
	reaches := func(grant natsgrant.Permissions, durables []string) []string {
		var found []string
		for _, durable := range durables {
			for _, verb := range []string{"CREATE", "INFO", "DELETE", "MSG.NEXT"} {
				if subject := "$JS.API.CONSUMER." + verb + "." + durable; admits(grant.Publish, subject) {
					found = append(found, subject)
				}
			}
			if subject := "$JS.ACK." + durable + ".1.1.1.1.0"; admits(grant.Publish, subject) {
				found = append(found, subject)
			}
		}
		return found
	}
	for name, grant := range map[string]natsgrant.Permissions{"ClickHouse()": natsgrant.ClickHouse(), "ConsumerAge()": natsgrant.ConsumerAge()} {
		require.Empty(t, reaches(grant, staging), "%s reaches a staging durable", name)
	}
	for name, grant := range map[string]natsgrant.Permissions{"ClickHouseStaging()": natsgrant.ClickHouseStaging(), "ClickHouseStagingConsumers()": natsgrant.ClickHouseStagingConsumers()} {
		require.Empty(t, reaches(grant, production), "%s reaches a production durable", name)
		require.Empty(t, grant.PublishDeny, "%s publish deny", name)
		require.Empty(t, grant.SubscribeDeny, "%s subscribe deny", name)
	}
	consumers := natsgrant.ClickHouseStagingConsumers()
	require.False(t, slices.ContainsFunc(consumers.Publish, func(entry string) bool {
		return strings.Contains(entry, ".MSG.") || strings.HasPrefix(entry, "$JS.ACK.") || strings.HasPrefix(entry, "$JS.API.STREAM.") || strings.HasPrefix(entry, "$JS.API.DIRECT.")
	}), "ClickHouseStagingConsumers() pulls, acknowledges or reads a stream: %q", consumers.Publish)
	t.Run("control: each staging grant reaches its own durables", func(t *testing.T) {
		require.Len(t, reaches(natsgrant.ClickHouseStaging(), staging), 6)
		require.Len(t, reaches(natsgrant.ClickHouseStagingConsumers(), staging), 6)
	})
}

// The listener that creates ClickHouse's notification durable at its start, under either grant a
// stream owner holds (Listener, or WebhookListener beside the GitHub webhook), may send that
// durable's info and its create, the two requests bus.Client.EnsureClickHouseDurable sends. The
// listener beside envoy-dispatch (Dispatch) may not send the create, which is why its start asks
// nothing; Dispatch's grant sends the info alone, which each pass of its github_rate messages reads
// before it publishes (githubrateevents.DurableReads).
// If this test fails because it is brittle, delete it.
func TestTheStreamOwnersMayCreateClickHousesDurableAndDispatchMayNot(t *testing.T) {
	t.Parallel()
	const info, create = "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications"
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":        natsgrant.Listener("example-hub"),
		"WebhookListener": natsgrant.WebhookListener("example-webhook"),
	} {
		for _, request := range []string{info, create} {
			require.True(t, admits(grant.Publish, request) && !admits(grant.PublishDeny, request), "%s may not send %s", name, request)
		}
	}
	dispatch := natsgrant.Dispatch("example-dispatch")
	require.False(t, admits(dispatch.Publish, create) && !admits(dispatch.PublishDeny, create), "Dispatch may send %s", create)
	require.True(t, admits(dispatch.Publish, info) && !admits(dispatch.PublishDeny, info), "Dispatch may not send %s", info)
}

// The consumer-age job's grant is exactly the info of ClickHouse's durable of each stream and that
// stream's stored-message get, and its own inbox prefix: it creates, pulls and acknowledges nothing.
// If this test fails because it is brittle, delete it.
func TestConsumerAgeGrantReadsAlone(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
			"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
			"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci",
			"$JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS",
		},
		Subscribe: []string{"_INBOX_envoy._consumer_age.>"},
	}, natsgrant.ConsumerAge())
}

// If this test fails because it is brittle, delete it.
func TestConsumerDrillGrantNamesOnlyTheDrillDurableAndNotificationStream(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-drill",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-drill",
			"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.clickhouse-drill",
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		},
		Subscribe: []string{"_INBOX_envoy._consumer_drill.>"},
	}, natsgrant.ConsumerDrill())
}
