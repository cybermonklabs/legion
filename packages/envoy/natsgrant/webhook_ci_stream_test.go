package natsgrant

import (
	"slices"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/topology"
)

// ciEventsAdmits reports whether an entry of publish admits subject, as nats-server matches an
// allow entry against a published subject.
func ciEventsAdmits(publish []string, subject string) bool {
	return slices.ContainsFunc(publish, func(entry string) bool { return natsserver.SubjectMatchesFilter(subject, entry) })
}

// The webhook listener's two grants follow Listener's and ListenerHost's lists with the calls of
// the listener's repairs durable (bus.ListenerCIRepairsDurable, ci_repairs_test.go) and then the CI
// events stream's info and create, since the webhook listener creates that stream when it is
// absent. No entry admits the stream's update, which would let the listener change a stream the
// topology table owns, nor its stored-message get, delete or purge. The control is a grant of every
// stream call, which admits each of them.
func TestTheWebhookListenersGrantsCreateTheCIEventsStreamAndChangeNothingOfIt(t *testing.T) {
	t.Parallel()
	const stream = topology.CIEventsStream
	repairs := []string{
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.listener-ci-repairs", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-ci-repairs",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.listener-ci-repairs", "$JS.ACK.ENVOY_NOTIFICATIONS.listener-ci-repairs.>",
	}
	created := []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.CREATE." + stream}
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
		after := len(base.Publish) + len(repairs)
		require.GreaterOrEqual(t, len(grant.Publish), after+len(created), "%s publish adds nothing to its listener set's", name)
		require.Equal(t, base.Publish, grant.Publish[:len(base.Publish)], "%s publish begins with its listener set's", name)
		require.Equal(t, repairs, grant.Publish[len(base.Publish):after], "%s publish after its listener set's", name)
		require.Equal(t, created, grant.Publish[after:after+len(created)], "%s publish after its repairs durable's", name)
		for _, subject := range forbidden {
			require.False(t, ciEventsAdmits(grant.Publish, subject), "%s publish admits %s", name, subject)
		}
	}
	for _, subject := range forbidden {
		require.True(t, ciEventsAdmits([]string{"$JS.API.STREAM.>"}, subject), "the control does not admit %s", subject)
	}
}

// A durable declared on the CI events stream's row of the topology table reaches both webhook
// listener grants, as it reaches the topology service's (Topology): its info, its create, and its
// create with a filter subject after the name, the subject nats.go v1.55.0 sends the create of a
// durable of one filter subject on. The table here is topology.Declared() with one durable added
// to that row; a durable of another row reaches neither grant.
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
	}
	for name, grant := range map[string]Permissions{
		"WebhookListener":     webhookListener(Listener("example-hub"), table),
		"WebhookListenerHost": webhookListener(ListenerHost("example-hub"), table),
	} {
		require.Equal(t, want, grant.Publish[len(grant.Publish)-len(want):], "%s publish ends with the declared durable's calls", name)
		require.True(t, ciEventsAdmits(grant.Publish, "$JS.API.CONSUMER.CREATE."+stream+".example-ci-reader.notifications.ci.acme.widgets.workflow_job"),
			"%s does not admit the filtered create nats.go sends", name)
		for _, entry := range grant.Publish {
			require.NotContains(t, entry, "example-measure-reader", "%s names a durable of another row", name)
		}
	}
}
