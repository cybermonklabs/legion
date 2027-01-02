package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestDispatchGrantForRunnerEventsNamesOnlyItsDurable(t *testing.T) {
	grant := natsgrant.Dispatch("example-dispatch", storeWords)
	for _, subject := range []string{
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.merge-bot-runner-events",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.merge-bot-runner-events",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.merge-bot-runner-events.notifications.legion.infra.mergebot.run.started",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.merge-bot-runner-events",
		"$JS.ACK.ENVOY_NOTIFICATIONS.merge-bot-runner-events.1.2.3.4.5",
	} {
		require.True(t, publishes(grant, subject), "Dispatch cannot publish %s", subject)
	}
	for _, subject := range []string{
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.another-runner-events",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.another-runner-events",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.another-runner-events",
		"$JS.ACK.ENVOY_NOTIFICATIONS.another-runner-events.1.2.3.4.5",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.merge-bot-runner-events",
	} {
		require.False(t, publishes(grant, subject), "Dispatch can publish %s", subject)
	}
}
