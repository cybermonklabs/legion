package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
)

// mergeBotRunEvents are the four events of a merge bot runner's run
// (internal/dispatch/mergebot/runner, EventKind), each the last token of its subject.
var mergeBotRunEvents = []string{"started", "finished", "unavailable", "published"}

// The merge bot runner's grant (MergeBotRunner) publishes the events of its runs for every Legion
// project token, notifications.legion.<token>.mergebot.run.<event>, and subscribes its own inbox
// prefix, and nothing else; and no other grant of the package may publish one of those events, a
// subject one token deeper among them, so the merge bot reads on that family the runner's events
// alone. Every grant built on the listener grant allows every notification topic, and its deny of
// the family is what refuses it there: the control is Dispatch's grant with that deny entry taken
// off, which publishes the event.
func TestOnlyTheMergeBotRunnersGrantPublishesItsRunEvents(t *testing.T) {
	require.Equal(t, "_INBOX_envoy._merge_bot_runner", natsgrant.MergeBotRunnerInbox)
	runner := natsgrant.MergeBotRunner()
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"notifications.legion.*.mergebot.run.*"},
		Subscribe: []string{"_INBOX_envoy._merge_bot_runner.>"},
	}, runner)
	grants := grantTable(t)
	require.Contains(t, grants, "MergeBotRunner()", "the grant table walks no runner grant, so the rows below would read every other grant alone")
	for _, token := range []string{"infra", "priv"} {
		for _, event := range mergeBotRunEvents {
			subject := contracts.MergeBotRunSubject(token, event)
			require.True(t, publishes(runner, subject), "the runner's grant does not publish %s", subject)
			for _, deeper := range []string{subject, subject + ".more"} {
				for name, grant := range grants {
					if name == "MergeBotRunner()" {
						continue
					}
					require.False(t, publishes(grant, deeper), "%s publishes %s (publish deny %q)", name, deeper, grant.PublishDeny)
				}
			}
		}
	}
	for _, other := range []string{
		"notifications.legion.wake",
		contracts.LegionWakeSubject("infra"),
		contracts.LegionStateSubject("infra"),
		contracts.MergeBotRunSubject("infra", "started") + ".more",
		"notifications.legion.infra.mergebot.other.started",
		contracts.AgentSubject("INFRA", "ses_a"),
	} {
		require.False(t, publishes(runner, other), "the runner's grant publishes %s, which is no event of a run", other)
	}
	t.Run("control: Dispatch's grant without the deny entry publishes the event", func(t *testing.T) {
		dispatch := natsgrant.Dispatch("example-dispatch")
		subject := contracts.MergeBotRunSubject("infra", "started")
		require.False(t, publishes(dispatch, subject))
		dispatch.PublishDeny = slices.DeleteFunc(dispatch.PublishDeny, func(entry string) bool {
			return entry == contracts.MergeBotRunSubject("*", ">")
		})
		require.True(t, publishes(dispatch, subject), "Dispatch's grant refuses %s without the deny entry too, so the rows above read no deny", subject)
	})
}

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
