package natsgrant

import (
	"slices"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/topology"
)

func ciEventsAdmits(publish []string, subject string) bool {
	return slices.ContainsFunc(publish, func(entry string) bool { return natsserver.SubjectMatchesFilter(subject, entry) })
}

// If this test fails because it is brittle, delete it.
func TestTheWebhookListenersGrantsCreateTheCIEventsStreamAndChangeNothingOfIt(t *testing.T) {
	t.Parallel()
	const stream = topology.CIEventsStream
	created := []string{topology.CICopiesSubjects, topology.CIReceiptsSubjects, "$JS.API.STREAM.INFO." + topology.CICopiesStream, "$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.CREATE." + stream}
	forbidden := []string{
		"$JS.API.STREAM.UPDATE." + stream,
		"$JS.API.STREAM.MSG.GET." + stream,
		"$JS.API.STREAM.DELETE." + stream,
		"$JS.API.STREAM.PURGE." + stream,
	}
	base, grant := Listener("example-hub", nil), WebhookListener("example-hub", nil)
	require.GreaterOrEqual(t, len(grant.Publish), len(base.Publish)+len(created), "WebhookListener adds nothing to Listener's publish")
	require.Equal(t, base.Publish, grant.Publish[:len(base.Publish)], "WebhookListener's publish begins with Listener's")
	for _, subject := range created {
		require.Contains(t, grant.Publish[len(base.Publish):], subject, "WebhookListener's publish after Listener's")
	}
	for _, subject := range forbidden {
		require.False(t, ciEventsAdmits(grant.Publish, subject), "WebhookListener's publish admits %s", subject)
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
	grant := webhookListener(Listener("example-hub", nil), table)
	callStart := slices.Index(grant.Publish, want[0])
	require.GreaterOrEqual(t, callStart, 0, "the grant has no declared durable calls")
	require.Equal(t, want, grant.Publish[callStart:callStart+len(want)], "the grant includes only the declared durable's calls in this group")
	require.True(t, ciEventsAdmits(grant.Publish, "$JS.API.CONSUMER.CREATE."+stream+".example-ci-reader.notifications.ci.acme.widgets.workflow_job"),
		"the grant does not admit the filtered create nats.go sends")
	for _, entry := range grant.Publish {
		require.NotContains(t, entry, "example-measure-reader", "the grant names a durable of another row")
	}
}

func TestCopyIncarnationAdvisoriesReachOnlyWebhookListeners(t *testing.T) {
	t.Parallel()
	const prefix = "$JS.EVENT.ADVISORY.STREAM."
	const info = "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"
	advisories := []string{prefix + "CREATED.ENVOY_CI_COPIES", prefix + "DELETED.ENVOY_CI_COPIES"}
	session, err := Session("ses_copy_epoch")
	require.NoError(t, err)
	listener := Listener("test-listener", nil)
	subscribes := func(g Permissions) bool {
		return ciEventsAdmits(g.Subscribe, advisories[0]) || ciEventsAdmits(g.Subscribe, advisories[1])
	}
	mutant := listener
	mutant.Subscribe = append(slices.Clone(listener.Subscribe), advisories[0])
	require.True(t, subscribes(mutant), "the control must detect one leaked advisory")
	for name, grant := range map[string]Permissions{
		"Listener": listener, "DispatchListener": DispatchListener("test-dispatch", nil),
		"Host": Host("test-host"), "Dispatch": Dispatch("test-dispatch", nil), "Session": session,
	} {
		require.False(t, subscribes(grant), "%s receives a copy-stream advisory", name)
		require.Equal(t, name == "Dispatch", ciEventsAdmits(grant.Publish, info), "%s can read copy-stream metadata", name)
	}
	webhook := WebhookListener("test-webhook", nil)
	require.Contains(t, webhook.Publish, info)
	for _, advisory := range advisories {
		require.Contains(t, webhook.Subscribe, advisory)
	}
	for _, subject := range []string{
		prefix + "CREATED.ENVOY_NOTIFICATIONS",
		prefix + "DELETED.ENVOY_NOTIFICATIONS",
		prefix + "UPDATED.ENVOY_CI_COPIES",
	} {
		require.False(t, ciEventsAdmits(webhook.Subscribe, subject), "webhook grant is not literal: %s", subject)
	}
}

func TestOnlyHeldOperatorCanInspectCopyBodiesAndPurge(t *testing.T) {
	t.Parallel()
	heldOnly := []string{"$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES", "$JS.API.STREAM.PURGE.ENVOY_CI_COPIES"}
	findHeldOnly := func(grant Permissions) []string {
		var found []string
		for _, subject := range heldOnly {
			if ciEventsAdmits(grant.Publish, subject) {
				found = append(found, subject)
			}
		}
		return found
	}
	for _, phase := range []OperatorPhase{OperatorPhaseReleased, OperatorPhasePrepare, OperatorPhaseHeld} {
		grant := Operator(phase)
		for _, metadata := range []string{"$JS.API.STREAM.INFO.ENVOY_CI_COPIES", "$JS.API.CONSUMER.INFO.ENVOY_CI_COPIES.dispatch-ci"} {
			require.Contains(t, grant.Publish, metadata, "%s metadata", phase)
		}
		if phase == OperatorPhaseHeld {
			require.Equal(t, heldOnly, findHeldOnly(grant))
			require.False(t, ciEventsAdmits(grant.Publish, "$JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS"))
		} else {
			require.Empty(t, findHeldOnly(grant), "%s can read bodies or purge", phase)
			control := grant
			control.Publish = append(slices.Clone(grant.Publish), heldOnly[1])
			require.Equal(t, heldOnly[1:2], findHeldOnly(control), "%s: leaked held purge must be detected", phase)
		}
	}
}
