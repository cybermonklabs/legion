package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// Cipher reads GitHub copies directly and the CI lane through a stream consumer. Its
// JetStream calls reach no other stream and cannot change a stream or delete a consumer.
func TestCipherGrantIsSubscribeOnlyOnGitHubCIEvents(t *testing.T) {
	grant := natsgrant.Cipher()
	require.Equal(t, []string{
		"notifications.github.*.*.ci.workflow_run.>",
		"notifications.github.*.*.ci.workflow_job.completed",
		"notifications.github.*.*.ci.status.>",
		"_INBOX_envoy._cipher.>",
	}, grant.Subscribe)
	require.Equal(t, append(natsgrant.CipherEvents(), natsgrant.CipherInbox+".>"), grant.Subscribe)
	require.Equal(t, []string{
		"_INBOX_envoy._cipher.>",
		"$JS.API.STREAM.INFO.ENVOY_CI_EVENTS",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS",
		"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.*",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_EVENTS.*",
		"$JS.ACK.ENVOY_CI_EVENTS.*.>",
	}, grant.Publish)
	direction, open := natsgrant.OpenDirection(grant)
	require.False(t, open, "the cipher grant opens its %s direction", direction)
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>"}, grant.PublishDeny)
	require.Equal(t, []string{"notifications.ci.>"}, grant.SubscribeDeny)
	for subject, want := range map[string]bool{
		"notifications.ci.acme.widgets.workflow_run":                    false,
		"notifications.ci.acme.widgets.workflow_job":                    false,
		"notifications.github.acme.widgets.ci.workflow_run.completed":   true,
		"notifications.github.acme.widgets.ci.workflow_run.requested":   true,
		"notifications.github.acme.widgets.ci.workflow_job.completed":   true,
		"notifications.github.acme.widgets.ci.status.success":           true,
		"notifications.github.acme.widgets.ci.workflow_job.in_progress": false,
		"notifications.github.acme.widgets.ci.check_run.completed":      false,
		"notifications.github.acme.widgets.pr.1":                        false,
		"notifications.dispatch.issue.X":                                false,
	} {
		require.Equal(t, want, subscribes(t, grant, subject), "subscribes %s", subject)
	}
	for _, subject := range []string{"notifications.github.acme.widgets.ci.status.success", "notifications.ci.acme.widgets.workflow_run", "notifications.role.X"} {
		require.False(t, publishes(grant, subject), "the cipher grant publishes %s", subject)
	}
	for subject, want := range map[string]bool{
		"$JS.API.STREAM.INFO.ENVOY_CI_EVENTS":                 true,
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS":             true,
		"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.generated":     true,
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_EVENTS.generated": true,
		"$JS.ACK.ENVOY_CI_EVENTS.generated.1.2.3.4.5":         true,
		"$JS.API.CONSUMER.DELETE.ENVOY_CI_EVENTS.generated":   false,
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS":         false,
		"$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS":               false,
	} {
		require.Equal(t, want, publishes(grant, subject), "publishes %s", subject)
	}
}

// CipherEvents and Cipher build their lists afresh at each call, so a caller that edits one changes
// no later call's.
func TestTheCipherListsAreTheCallersToChange(t *testing.T) {
	events := natsgrant.CipherEvents()
	events[0] = "edited"
	grant := natsgrant.Cipher()
	grant.Subscribe[1] = "edited"
	grant.PublishDeny[0] = "edited"
	require.Equal(t, "notifications.github.*.*.ci.workflow_run.>", natsgrant.CipherEvents()[0])
	require.Equal(t, "notifications.github.*.*.ci.workflow_job.completed", natsgrant.Cipher().Subscribe[1])
	require.Equal(t, "notifications.dispatch.>", natsgrant.Cipher().PublishDeny[0])
}
