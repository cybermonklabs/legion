package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// The broker's own NATS client, kind cipher, subscribes exactly GitHub's CI events its event reader
// keeps generations by: the CI lane's workflow_run and workflow_job deliveries, and GitHub's lane's
// copies of every workflow_run, of the completed workflow_job and of every status. It publishes
// its own inbox prefix under the reply root alone, which no client subscribes, since an empty allow
// list would open the direction; it holds no JetStream API call; and it denies a publish on each of
// the three lanes, of which it publishes none. A message on GitHub's lane that is no CI copy, a
// pull request's, is not among what it subscribes, and neither is a copy of a workflow_job that is
// not completed.
func TestCipherGrantIsSubscribeOnlyOnGitHubCIEvents(t *testing.T) {
	grant := natsgrant.Cipher()
	require.Equal(t, []string{
		"notifications.ci.*.*.workflow_run",
		"notifications.ci.*.*.workflow_job",
		"notifications.github.*.*.ci.workflow_run.>",
		"notifications.github.*.*.ci.workflow_job.completed",
		"notifications.github.*.*.ci.status.>",
	}, grant.Subscribe)
	require.Equal(t, natsgrant.CipherEvents(), grant.Subscribe, "the grant subscribes what the reader subscribes")
	require.Equal(t, []string{"_INBOX_envoy._cipher.>"}, grant.Publish)
	require.Equal(t, natsgrant.CipherInbox+".>", grant.Publish[0])
	for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
		require.False(t, strings.HasPrefix(entry, "$JS."), "the cipher grant names the JetStream entry %q", entry)
	}
	direction, open := natsgrant.OpenDirection(grant)
	require.False(t, open, "the cipher grant opens its %s direction", direction)
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>"}, grant.PublishDeny)
	require.Empty(t, grant.SubscribeDeny)
	for subject, want := range map[string]bool{
		"notifications.ci.acme.widgets.workflow_run":                    true,
		"notifications.ci.acme.widgets.workflow_job":                    true,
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
}

// CipherEvents and Cipher build their lists afresh at each call, so a caller that edits one changes
// no later call's.
func TestTheCipherListsAreTheCallersToChange(t *testing.T) {
	events := natsgrant.CipherEvents()
	events[0] = "edited"
	grant := natsgrant.Cipher()
	grant.Subscribe[1] = "edited"
	grant.PublishDeny[0] = "edited"
	require.Equal(t, "notifications.ci.*.*.workflow_run", natsgrant.CipherEvents()[0])
	require.Equal(t, "notifications.ci.*.*.workflow_job", natsgrant.Cipher().Subscribe[1])
	require.Equal(t, "notifications.dispatch.>", natsgrant.Cipher().PublishDeny[0])
}
