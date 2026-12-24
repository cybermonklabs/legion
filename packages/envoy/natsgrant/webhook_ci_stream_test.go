package natsgrant

import (
	"slices"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

func ciEventsAdmits(publish []string, subject string) bool {
	return slices.ContainsFunc(publish, func(entry string) bool { return natsserver.SubjectMatchesFilter(subject, entry) })
}

func TestTheWebhookListenersGrantsCreateTheCIEventsStreamAndChangeNothingOfIt(t *testing.T) {
	t.Parallel()
	const stream = topology.CIEventsStream
	created := []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.CREATE." + stream}
	redelivery := KVWrite(bus.WebhookRedeliveryBucket)
	forbidden := []string{
		"$JS.API.STREAM.UPDATE." + stream,
		"$JS.API.STREAM.MSG.GET." + stream,
		"$JS.API.STREAM.DELETE." + stream,
		"$JS.API.STREAM.PURGE." + stream,
	}
	for name, pair := range map[string][2]Permissions{
		"WebhookListener":     {Listener("example-hub"), WebhookListener("example-hub")},
		"WebhookListenerHost": {ListenerHost("example-hub"), WebhookListenerHost("example-hub")},
	} {
		base, grant := pair[0], pair[1]
		require.GreaterOrEqual(t, len(grant.Publish), len(base.Publish)+len(redelivery)+len(created), "%s publish adds nothing to its listener set's", name)
		require.Equal(t, base.Publish, grant.Publish[:len(base.Publish)], "%s publish begins with its listener set's", name)
		added := grant.Publish[len(base.Publish):]
		require.Equal(t, redelivery, added[:len(redelivery)], "%s publish after its listener set's", name)
		require.Equal(t, created, added[len(redelivery):len(redelivery)+len(created)], "%s publish after the redelivery bucket's", name)
		for _, subject := range forbidden {
			require.False(t, ciEventsAdmits(grant.Publish, subject), "%s publish admits %s", name, subject)
		}
	}
	for _, subject := range forbidden {
		require.True(t, ciEventsAdmits([]string{"$JS.API.STREAM.>"}, subject), "the control does not admit %s", subject)
	}
}

// If this test fails because it is brittle, delete it.
func TestADurableDeclaredOnTheCIEventsRowReachesTheWebhookListenersGrants(t *testing.T) {
	t.Parallel()
	const stream = topology.CIEventsStream
	table := topology.Declared()
	row := slices.IndexFunc(table, func(store topology.Store) bool { return store.Name() == stream })
	require.GreaterOrEqual(t, row, 0, "topology.Declared() holds no row of %s", stream)
	table[row].Consumers = append(table[row].Consumers, topology.Consumer{Config: nats.ConsumerConfig{
		Durable: "example-ci-reader", FilterSubject: "notifications.ci.acme.widgets.workflow_job",
	}})
	other := slices.IndexFunc(table, func(store topology.Store) bool { return store.Name() == topology.MeasureStream })
	require.GreaterOrEqual(t, other, 0, "topology.Declared() holds no row of %s", topology.MeasureStream)
	table[other].Consumers = append(table[other].Consumers, topology.Consumer{Config: nats.ConsumerConfig{Durable: "example-measure-reader"}})
	want := []string{
		"$JS.API.CONSUMER.INFO." + stream + ".example-ci-reader",
		"$JS.API.CONSUMER.CREATE." + stream + ".example-ci-reader",
		"$JS.API.CONSUMER.CREATE." + stream + ".example-ci-reader.>",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.listener-ci-repairs",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-ci-repairs",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.listener-ci-repairs",
		"$JS.ACK.ENVOY_NOTIFICATIONS.listener-ci-repairs.>",
	}
	for name, grant := range map[string]Permissions{
		"WebhookListener":     webhookListener(Listener("example-hub"), table),
		"WebhookListenerHost": webhookListener(ListenerHost("example-hub"), table),
	} {
		require.Equal(t, want, grant.Publish[len(grant.Publish)-len(want):], "%s publish ends with the declared durable's calls and the repair calls", name)
		require.True(t, ciEventsAdmits(grant.Publish, "$JS.API.CONSUMER.CREATE."+stream+".example-ci-reader.notifications.ci.acme.widgets.workflow_job"),
			"%s does not admit the filtered create nats.go sends", name)
		for _, entry := range grant.Publish {
			require.NotContains(t, entry, "example-measure-reader", "%s names a durable of another row", name)
		}
	}
}
