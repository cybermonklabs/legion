package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// The wake readers of the projects ACME and PEER and of theorem-session's watch, written out from
// the spec's list rather than computed from natsgrant's own tables.
var wakeReadersOfACMEAndPEER = []string{
	"legion-go-ACME-wake", "legion-go-ACME-private-wake", "legion-go-ACME-wake-project", "legion-go-ACME-wake-project%2",
	"legion-go-PEER-wake", "legion-go-PEER-private-wake", "legion-go-PEER-wake-project", "legion-go-PEER-wake-project%2",
	"theorem-session-watch-wake",
}

func wakeAdvisoriesOf(t *testing.T, projects ...string) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.WakeAdvisories(projects)
	require.NoError(t, err, "WakeAdvisories(%q)", projects)
	return grant
}

// If this test fails because it is brittle, delete it.
func TestWakeReadersAreTheDaemonsWakeReadersAndTheWatchs(t *testing.T) {
	t.Parallel()
	readers, err := natsgrant.WakeReaders([]string{"ACME", "PEER"})
	require.NoError(t, err)
	require.ElementsMatch(t, wakeReadersOfACMEAndPEER, readers)
	none, err := natsgrant.WakeReaders(nil)
	require.NoError(t, err)
	require.Equal(t, []string{"theorem-session-watch-wake"}, none, "a hub with no Legion project still has the watch's reader")
}

// For each wake reader, by its full name, the grant subscribes its MSG_TERMINATED and
// MAX_DELIVERIES advisories and the acknowledgements of its messages, and nothing else; it
// publishes only on its own inbox, so it calls no JetStream API.
func TestWakeAdvisoriesSubscribesEachWakeReadersAdvisoriesAndAcksAlone(t *testing.T) {
	t.Parallel()
	grant := wakeAdvisoriesOf(t, "ACME", "PEER")
	var want []string
	for _, reader := range wakeReadersOfACMEAndPEER {
		want = append(want,
			"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_NOTIFICATIONS."+reader,
			"$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES.ENVOY_NOTIFICATIONS."+reader,
			"$JS.ACK.ENVOY_NOTIFICATIONS."+reader+".>",
		)
	}
	require.ElementsMatch(t, want, grant.Subscribe)
	require.Empty(t, grant.SubscribeDeny)
	require.Equal(t, []string{"_INBOX_envoy._wake_advisories.>"}, grant.Publish)
	require.Equal(t, natsgrant.WakeAdvisoriesInbox+".>", grant.Publish[0])

	for _, reader := range wakeReadersOfACMEAndPEER {
		for _, subject := range []string{
			"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_NOTIFICATIONS." + reader,
			"$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES.ENVOY_NOTIFICATIONS." + reader,
			"$JS.ACK.ENVOY_NOTIFICATIONS." + reader + ".1.7.7.1700000000000000000.0",
		} {
			require.True(t, subscribes(t, grant, subject), "the grant refuses %s", subject)
		}
		for _, call := range []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS." + reader,
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + reader,
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS." + reader,
			"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + reader,
			"$JS.ACK.ENVOY_NOTIFICATIONS." + reader + ".1.7.7.1700000000000000000.0",
		} {
			require.False(t, admits(grant.Publish, call), "the grant publishes %s", call)
		}
	}
	for _, call := range []string{"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.INFO"} {
		require.False(t, admits(grant.Publish, call), "the grant publishes %s", call)
	}
}

// The grant refuses the advisories and acknowledgements of every consumer that is not a wake reader,
// every other advisory of a wake reader, and the wildcards that would reach them.
func TestWakeAdvisoriesRefusesEveryOtherConsumerAndAdvisory(t *testing.T) {
	t.Parallel()
	grant := wakeAdvisoriesOf(t, "ACME", "PEER")
	for _, consumer := range []string{
		"legion-go-ACME-dispatch", "legion-go-ACME-kept", "legion-go-ACME-project",
		"legion-go-ACME-wake%2", "legion-go-ACME-private-wake%2", "legion-go-ACME-wake-project%3",
		"legion-go-OTHER-wake", "legion-go-OTHER-wake-project", "clickhouse-notifications", "theorem-session-watch-wake%2",
	} {
		for _, subject := range []string{
			"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_NOTIFICATIONS." + consumer,
			"$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES.ENVOY_NOTIFICATIONS." + consumer,
			"$JS.ACK.ENVOY_NOTIFICATIONS." + consumer + ".1.7.7.1700000000000000000.0",
		} {
			require.False(t, subscribes(t, grant, subject), "the grant admits %s", subject)
		}
	}
	for _, subject := range []string{
		"$JS.EVENT.ADVISORY.CONSUMER.CREATED.ENVOY_NOTIFICATIONS.legion-go-ACME-wake",
		"$JS.EVENT.ADVISORY.CONSUMER.DELETED.ENVOY_NOTIFICATIONS.legion-go-ACME-wake",
		"$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED.ENVOY_NOTIFICATIONS.legion-go-ACME-wake",
		"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_CI_EVENTS.legion-go-ACME-wake",
		"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_NOTIFICATIONS.*",
		"$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES.ENVOY_NOTIFICATIONS.*",
		"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.>",
		"$JS.ACK.ENVOY_NOTIFICATIONS.*.>",
		"$JS.ACK.ENVOY_NOTIFICATIONS.>",
		"$JS.ACK._.legion-go-ACME-wake.>",
		"notifications.legion.wake",
		"private.ACME.notifications.legion.wake",
		"_INBOX.>",
	} {
		require.False(t, subscribes(t, grant, subject), "the grant admits %s", subject)
	}
}

// An invalid project key refuses the grant, so the auth service answers no grant rather than one
// that names a consumer outside the inventory.
func TestWakeAdvisoriesRefusesAnInvalidProjectKey(t *testing.T) {
	t.Parallel()
	for _, projects := range [][]string{{"acme"}, {"ACME", ""}, {"AC.ME"}, {"AC*"}} {
		_, err := natsgrant.WakeAdvisories(projects)
		require.Error(t, err, "WakeAdvisories(%q)", projects)
	}
}

// The account layout carries the two advisories of every consumer of ENVOY_NOTIFICATIONS into
// CLIENTS; the grant chooses among them by name.
func TestWakeReaderAdvisoriesAreTheTwoAdvisoriesOfEveryNotificationConsumer(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{
		"$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_NOTIFICATIONS.*",
		"$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES.ENVOY_NOTIFICATIONS.*",
	}, natsgrant.WakeReaderAdvisories())
}
