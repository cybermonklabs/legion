package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

var taskBucketCalls = []string{
	"$JS.API.STREAM.INFO.KV_legion_tasks",
	"$JS.API.STREAM.CREATE.KV_legion_tasks",
	"$JS.API.STREAM.UPDATE.KV_legion_tasks",
	"$JS.API.STREAM.PURGE.KV_legion_tasks",
	"$JS.API.DIRECT.GET.KV_legion_tasks.>",
	"$JS.API.STREAM.MSG.GET.KV_legion_tasks",
	"$KV.legion_tasks.>",
	"$JS.API.CONSUMER.CREATE.KV_legion_tasks.>",
	"$JS.API.CONSUMER.DELETE.KV_legion_tasks.>",
	"$JS.FC.KV_legion_tasks.>",
}

// If this test fails because it is brittle, delete it.
func TestListenerGrantsHoldNoTaskBucketSubjects(t *testing.T) {
	const id = "example-host-a"
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener(id, storeWords),
		"ListenerHost":        natsgrant.ListenerHost(id, storeWords),
		"WebhookListener":     natsgrant.WebhookListener(id, storeWords),
		"WebhookListenerHost": natsgrant.WebhookListenerHost(id, storeWords),
		"Host":                natsgrant.Host(id),
		"Dispatch":            natsgrant.Dispatch(id, storeWords),
		"DispatchListener":    natsgrant.DispatchListener(id, storeWords),
		"SessionPattern":      natsgrant.SessionPattern(),
		"Session":             session,
		"Edge":                edge(t, id, "OTHER", "PRIV"),
	} {
		t.Run(name, func(t *testing.T) {
			for _, entry := range slices.Concat(grant.Publish, grant.Subscribe, grant.PublishDeny, grant.SubscribeDeny) {
				require.NotContains(t, entry, "legion_tasks", "the grant names the task bucket in %q", entry)
			}
			require.Empty(t, collisions(grant, taskBucketCalls), "the grant publishes a subject of the task bucket")
		})
	}
	requireTheWholeJetStreamAPICollides(t, taskBucketCalls)
}

// If this test fails because it is brittle, delete it.
func TestDaemonHoldsNoSubjectOfTheTaskBucket(t *testing.T) {
	daemon := natsgrant.Daemon()
	require.NotEmpty(t, daemon.Publish, "Daemon() publishes nothing, so no entry can collide")
	for _, entry := range slices.Concat(daemon.Publish, daemon.Subscribe, daemon.PublishDeny, daemon.SubscribeDeny) {
		require.NotContains(t, entry, "legion_tasks", "Daemon() names the task bucket in %q", entry)
	}
	require.Empty(t, collisions(daemon, taskBucketCalls), "Daemon() publishes a subject of the task bucket")
	t.Run("control: a grant of the bucket's writes", func(t *testing.T) {
		var want []string
		for _, subject := range taskBucketCalls {
			if subject != "$JS.API.STREAM.PURGE.KV_legion_tasks" {
				want = append(want, subject+" collides with "+subject)
			}
		}
		require.Equal(t, want, collisions(natsgrant.Permissions{Publish: natsgrant.KVWrite("legion_tasks")}, taskBucketCalls))
	})
}
