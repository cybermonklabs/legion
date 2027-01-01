package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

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
func TestTheStreamOwnersMayCreateClickHousesDurableAndDispatchMayNot(t *testing.T) {
	t.Parallel()
	const info, create = "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications"
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":        natsgrant.Listener("example-hub", storeWords),
		"WebhookListener": natsgrant.WebhookListener("example-webhook", storeWords),
	} {
		for _, request := range []string{info, create} {
			require.True(t, admits(grant.Publish, request) && !admits(grant.PublishDeny, request), "%s may not send %s", name, request)
		}
	}
	dispatch := natsgrant.Dispatch("example-dispatch", storeWords)
	require.False(t, admits(dispatch.Publish, create) && !admits(dispatch.PublishDeny, create), "Dispatch may send %s", create)
	require.True(t, admits(dispatch.Publish, info) && !admits(dispatch.PublishDeny, info), "Dispatch may not send %s", info)
}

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
