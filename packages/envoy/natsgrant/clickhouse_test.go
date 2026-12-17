package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// ClickHouse's grant is exactly the info, pull and acknowledgements of its two durables, which are
// the subjects its NATS table engine sends (the identity rig reads them from the servers' trace
// logs), and the reply inboxes its client subscribes. An entry beyond this list, or one missing
// from it, fails here.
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

// The consumer-age job's grant is exactly each stream's info and stored-message get and the info of
// ClickHouse's durable of it, and its own inbox prefix: it creates, pulls and acknowledges nothing.
func TestConsumerAgeGrantReadsAlone(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
			"$JS.API.STREAM.INFO.ENVOY_CI_EVENTS",
			"$JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS",
			"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci",
		},
		Subscribe: []string{"_INBOX_consumer_age.>"},
	}, natsgrant.ConsumerAge())
}
