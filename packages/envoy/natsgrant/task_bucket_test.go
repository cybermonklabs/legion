package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// listenerTaskBucketReads are the reads of the Legion daemons' task bucket that Listener and
// ListenerHost list after the session consumers' calls, written out literally: the bucket's stream
// info, its direct and stored-message gets, its watch's consumer create and delete, and their
// flow-control replies. No create, update or write of the bucket: the daemon is its one writer.
var listenerTaskBucketReads = []string{
	"$JS.API.STREAM.INFO.KV_legion_tasks",
	"$JS.API.DIRECT.GET.KV_legion_tasks.>",
	"$JS.API.STREAM.MSG.GET.KV_legion_tasks",
	"$JS.API.CONSUMER.CREATE.KV_legion_tasks.>",
	"$JS.API.CONSUMER.DELETE.KV_legion_tasks.>",
	"$JS.FC.KV_legion_tasks.>",
}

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

// The daemon is the task bucket's one writer, and its grant holds no subject of the bucket: no
// entry of Daemon names the bucket or its stream, and no publish entry of it collides, by
// nats-server's own rule for two subjects one literal subject could both match (SubjectsCollide),
// with a call on the bucket. The daemon code that writes the bucket brings the daemon's grant. The
// control is a grant of the calls a writer of the bucket makes (KVWrite), which collides with every
// call but the stream's create, update and purge, none of which KVWrite holds.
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
			switch subject {
			case "$JS.API.STREAM.CREATE.KV_legion_tasks", "$JS.API.STREAM.UPDATE.KV_legion_tasks", "$JS.API.STREAM.PURGE.KV_legion_tasks":
			default:
				want = append(want, subject+" collides with "+subject)
			}
		}
		require.Equal(t, want, collisions(natsgrant.Permissions{Publish: natsgrant.KVWrite("legion_tasks")}, taskBucketCalls))
	})
}
