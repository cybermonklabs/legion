package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// privateProjectsReads are the subjects of the calls a listener reads the private-projects bucket
// with, written out literally: the stream's info, its leader read of a key, its watch's consumer
// create and delete, and their flow-control replies.
var privateProjectsReads = []string{
	"$JS.API.STREAM.INFO.KV_envoy_private_projects",
	"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
	"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>",
	"$JS.FC.KV_envoy_private_projects.>",
}

// privateProjectsWrites are the private-projects bucket's subjects only a writer of it sends: the
// stream's create and update, and a write to any key.
var privateProjectsWrites = []string{
	"$JS.API.STREAM.CREATE.KV_envoy_private_projects",
	"$JS.API.STREAM.UPDATE.KV_envoy_private_projects",
	"$KV.envoy_private_projects.PRIV",
}

// The listener's read of the private-projects bucket is its five read calls and no write: no
// entry collides, by nats-server's rule for two subjects one literal subject could both match,
// with the stream's create or update or a key's write. The control is the bucket's write set,
// which collides with each of those.
func TestThePrivateProjectsReadIsItsFiveReadsAndNoWrite(t *testing.T) {
	t.Parallel()
	read := natsgrant.PrivateProjectsRead()
	require.Equal(t, privateProjectsReads, read)
	require.Empty(t, collisions(natsgrant.Permissions{Publish: read}, privateProjectsWrites), "the listener's read of the bucket may write it")
	t.Run("control: the bucket's write set writes it", func(t *testing.T) {
		var want []string
		for _, entry := range natsgrant.PrivateProjectsWrite() {
			for _, subject := range privateProjectsWrites {
				if collides := collisions(natsgrant.Permissions{Publish: []string{entry}}, []string{subject}); len(collides) > 0 {
					want = append(want, collides...)
				}
			}
		}
		require.Equal(t, []string{
			"$JS.API.STREAM.CREATE.KV_envoy_private_projects collides with $JS.API.STREAM.CREATE.KV_envoy_private_projects",
			"$JS.API.STREAM.UPDATE.KV_envoy_private_projects collides with $JS.API.STREAM.UPDATE.KV_envoy_private_projects",
			"$KV.envoy_private_projects.> collides with $KV.envoy_private_projects.PRIV",
		}, want)
	})
}

// Dispatch's write of the private-projects bucket is the KV calls of that bucket alone
// (natsgrant.KVWrite), and it holds every subject of the listener's read, so the listener beside
// envoy-dispatch, which connects as Dispatch, reads the bucket through it.
func TestThePrivateProjectsWriteIsTheBucketsKVCallsAndHoldsTheRead(t *testing.T) {
	t.Parallel()
	write := natsgrant.PrivateProjectsWrite()
	require.Equal(t, []string{
		"$JS.API.STREAM.INFO.KV_envoy_private_projects",
		"$JS.API.STREAM.CREATE.KV_envoy_private_projects",
		"$JS.API.STREAM.UPDATE.KV_envoy_private_projects",
		"$JS.API.DIRECT.GET.KV_envoy_private_projects.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
		"$KV.envoy_private_projects.>",
		"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.>",
		"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>",
		"$JS.FC.KV_envoy_private_projects.>",
	}, write)
	for _, subject := range privateProjectsReads {
		require.Contains(t, write, subject, "Dispatch's write of the bucket lacks the read %s", subject)
	}
}

// No grant a hub renders for a static user, nor any other grant this package builds, reaches a
// call on the private-projects bucket: only the auth service adds the bucket's calls, to the
// answers of Dispatch and the listeners (internal/cipher/natscallout). The exceptions are each
// named here with what they reach: the measurement job and the JetStream reader read every
// stream's info, and the held operator may delete any consumer of any stream. None of them reads a
// key. The control is a grant of the bucket's write set, which reaches each subject.
func TestNoStaticGrantReachesThePrivateProjectsBucket(t *testing.T) {
	t.Parallel()
	subjects := append(append([]string{}, privateProjectsReads...), privateProjectsWrites...)
	got := map[string][]string{}
	grants := grantTable(t)
	require.NotEmpty(t, grants, "the walk read no grant")
	for name, grant := range grants {
		if reached := collisions(grant, subjects); len(reached) > 0 {
			got[name] = reached
		}
	}
	everyStreamsInfo := []string{"$JS.API.STREAM.INFO.* collides with $JS.API.STREAM.INFO.KV_envoy_private_projects"}
	require.Equal(t, map[string][]string{
		"Measure()":      everyStreamsInfo,
		"JSRead()":       everyStreamsInfo,
		"Operator(held)": {"$JS.API.CONSUMER.DELETE.*.* collides with $JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>"},
	}, got)
	t.Run("control: the bucket's write set reaches every subject", func(t *testing.T) {
		grant := natsgrant.Permissions{Publish: natsgrant.PrivateProjectsWrite()}
		for _, subject := range subjects {
			require.NotEmpty(t, collisions(grant, []string{subject}), "the write set does not reach %s", subject)
		}
	})
}
