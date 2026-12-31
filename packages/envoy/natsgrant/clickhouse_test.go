package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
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

// The consumer-age job reads the info of ClickHouse's two durables, of each wake reader of each
// listed Legion project and of theorem-session's watch, and the two streams' stored messages one at a
// time, and it subscribes its own inbox. It reads the info of no other consumer and the stored
// messages of no other stream, and it creates, pulls, acknowledges and deletes no wake reader. The
// readers are written out as the spec names them (INFRA-9380, R23), not read from DaemonConsumers,
// which the grant reads.
func TestConsumerAgeReadsEachWakeReaderAndNoOtherDaemonConsumer(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.ConsumerAge(natsgrant.ConsumerAgeScope{Projects: []string{"ACME", "PEER"}, Copier: true})
	require.NoError(t, err)
	permits := func(subject string) bool {
		return admits(grant.Publish, subject) && !admits(grant.PublishDeny, subject)
	}
	const notifications = "ENVOY_NOTIFICATIONS."
	readers := []string{
		"legion-go-ACME-wake", "legion-go-ACME-private-wake", "legion-go-ACME-wake-project",
		"legion-go-PEER-wake", "legion-go-PEER-private-wake", "legion-go-PEER-wake-project",
		"theorem-session-watch-wake",
	}
	for _, reader := range readers {
		require.True(t, permits("$JS.API.CONSUMER.INFO."+notifications+reader), "consumer-age may not read the info of %s", reader)
		for _, call := range []string{
			"$JS.API.CONSUMER.CREATE." + notifications + reader,
			"$JS.API.CONSUMER.CREATE." + notifications + reader + ".notifications.legion.wake",
			"$JS.API.CONSUMER.DURABLE.CREATE." + notifications + reader,
			"$JS.API.CONSUMER.MSG.NEXT." + notifications + reader,
			"$JS.ACK." + notifications + reader + ".1.1.1.1.0",
			"$JS.API.CONSUMER.DELETE." + notifications + reader,
		} {
			require.False(t, permits(call), "consumer-age may send %s", call)
		}
	}
	for _, read := range []string{
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
		"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS",
	} {
		require.True(t, permits(read), "consumer-age may not send %s", read)
	}
	reply := natsgrant.ConsumerAgeInbox + ".example.1"
	require.True(t, admits(grant.Subscribe, reply) && !admits(grant.SubscribeDeny, reply), "consumer-age may not take the answers on %s", reply)
	rows, err := natsgrant.DaemonConsumers("ACME")
	require.NoError(t, err)
	for _, row := range rows {
		if !slices.Contains(readers, row.Name) {
			require.False(t, permits("$JS.API.CONSUMER.INFO."+notifications+row.Name), "consumer-age may read the info of %s", row.Name)
		}
	}
	for _, call := range []string{
		"$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.INFO." + notifications + "*",
	} {
		require.False(t, permits(call), "consumer-age may send %s", call)
	}
	// Each publish entry is a read on the notification or CI stream, and each consumer whose info it
	// reads is one that this test requires above: a wake reader, the watch reader or a ClickHouse
	// durable on its own stream.
	infos := map[string][]string{
		bus.Stream:              append(slices.Clone(readers), "clickhouse-notifications"),
		topology.CIEventsStream: {"clickhouse-ci"},
	}
	for _, entry := range grant.Publish {
		require.False(t, strings.ContainsAny(entry, "*>"), "consumer-age's publish entry %s holds a wildcard", entry)
		if stream, ok := strings.CutPrefix(entry, "$JS.API.STREAM.MSG.GET."); ok {
			require.Contains(t, infos, stream, "consumer-age's publish entry %s reads the stored messages of a stream other than %s and %s", entry, bus.Stream, topology.CIEventsStream)
			continue
		}
		target, ok := strings.CutPrefix(entry, "$JS.API.CONSUMER.INFO.")
		require.True(t, ok, "consumer-age's publish entry %s is neither a consumer info nor a stored-message read", entry)
		stream, consumer, _ := strings.Cut(target, ".")
		require.Contains(t, infos, stream, "consumer-age's publish entry %s reads a consumer of a stream other than %s and %s", entry, bus.Stream, topology.CIEventsStream)
		require.Contains(t, infos[stream], consumer, "consumer-age's publish entry %s reads the info of a consumer that the job does not read", entry)
	}
	for _, entry := range grant.Subscribe {
		require.True(t, strings.HasPrefix(entry, natsgrant.ConsumerAgeInbox+"."), "consumer-age's subscribe entry %s is outside its inbox", entry)
	}
	require.Empty(t, grant.PublishDeny)
	require.Empty(t, grant.SubscribeDeny)
	_, err = natsgrant.ConsumerAge(natsgrant.ConsumerAgeScope{Projects: []string{"acme"}, Copier: true})
	require.ErrorContains(t, err, `invalid daemon project "acme"`)
}

// A consumer-age entry that lists projects reads the info of each wake reader of those projects and
// of theorem-session's watch, and the notification stream's stored messages. It reads nothing of the
// ClickHouse copier, no reader of an unlisted project and no stored message of the CI events stream.
// The subjects are written out as the spec and the wire contract name them (INFRA-9380, R23).
func TestConsumerAgeWithAProjectListReadsOnlyItsProjectsWakeReaders(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.ConsumerAge(natsgrant.ConsumerAgeScope{Projects: []string{"ACME"}})
	require.NoError(t, err)
	permits := func(subject string) bool {
		return admits(grant.Publish, subject) && !admits(grant.PublishDeny, subject)
	}
	readers := []string{
		"legion-go-ACME-wake", "legion-go-ACME-private-wake", "legion-go-ACME-wake-project",
		"theorem-session-watch-wake",
	}
	for _, reader := range readers {
		require.True(t, permits("$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS."+reader), "the listed consumer-age may not read the info of %s", reader)
	}
	require.True(t, permits("$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"), "the listed consumer-age may not read the notification stream's stored messages")
	for _, read := range []string{
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-PEER-wake",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-PEER-private-wake",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-PEER-wake-project",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
		"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci",
		"$JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS",
	} {
		require.False(t, permits(read), "the listed consumer-age may send %s", read)
	}
	reply := natsgrant.ConsumerAgeInbox + ".example.1"
	require.True(t, admits(grant.Subscribe, reply) && !admits(grant.SubscribeDeny, reply), "the listed consumer-age may not take the answers on %s", reply)
	// Each publish entry is the notification stream's stored-message read or the info of a reader
	// that this test requires above.
	for _, entry := range grant.Publish {
		if entry == "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS" {
			continue
		}
		consumer, ok := strings.CutPrefix(entry, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.")
		require.True(t, ok, "the listed consumer-age's publish entry %s is neither a notification reader's info nor the notification stream's stored-message read", entry)
		require.Contains(t, readers, consumer, "the listed consumer-age's publish entry %s reads the info of a consumer that the job does not read", entry)
	}
	for _, entry := range grant.Subscribe {
		require.True(t, strings.HasPrefix(entry, natsgrant.ConsumerAgeInbox+"."), "the listed consumer-age's subscribe entry %s is outside its inbox", entry)
	}
	require.Empty(t, grant.PublishDeny)
	require.Empty(t, grant.SubscribeDeny)
	_, err = natsgrant.ConsumerAge(natsgrant.ConsumerAgeScope{Projects: []string{"acme"}})
	require.ErrorContains(t, err, `invalid daemon project "acme"`)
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
