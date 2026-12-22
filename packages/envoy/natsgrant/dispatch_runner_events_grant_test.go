package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// Dispatch can create, update, bind and pull its runner-events durable, but cannot delete it
// or pull or create a different durable through this grant.
func TestDispatchGrantForRunnerEventsNamesOnlyItsDurable(t *testing.T) {
	grant := natsgrant.Dispatch("example-dispatch")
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
