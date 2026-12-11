package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// taskBucketCalls are the subjects of every call a client makes on the task bucket, written out
// literally and as wide as a grant names them: its stream's info, create, update and purge, its
// direct and stored-message gets, the writes to its keys, its watch's consumer create and delete,
// and their flow-control replies.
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

// The listener family, host, Dispatch and session grants hold no subject of the task bucket.
// Topology keeps its declared store's provisioning calls and is not a serving grant.
// The daemon's grant is checked separately.
func TestListenerGrantsHoldNoTaskBucketSubjects(t *testing.T) {
	const id = "example-host-a"
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener(id),
		"ListenerHost":        natsgrant.ListenerHost(id),
		"WebhookListener":     natsgrant.WebhookListener(id),
		"WebhookListenerHost": natsgrant.WebhookListenerHost(id),
		"Host":                natsgrant.Host(id),
		"Dispatch":            natsgrant.Dispatch(id),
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

// The daemon's grant holds no subject of the task bucket: no entry of Daemon names the bucket or
// its stream, and no publish entry of it collides, by nats-server's own rule for two subjects one
// literal subject could both match (SubjectsCollide), with a call on the bucket. The control is a
// grant of the calls a writer of the bucket makes (KVWrite), which collides with every call but
// the purge, which KVWrite does not hold.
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
