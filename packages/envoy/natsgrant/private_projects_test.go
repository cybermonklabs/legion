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

// privateProjectsWrites are the stream changes and key write a listener must not publish.
var privateProjectsWrites = []string{
	"$JS.API.STREAM.CREATE.KV_envoy_private_projects",
	"$JS.API.STREAM.UPDATE.KV_envoy_private_projects",
	"$KV.envoy_private_projects.PRIV",
}

// The listener's read has five calls and no stream or key write. The writer's key grant is the
// control for the key-write collision.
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
			"$KV.envoy_private_projects.> collides with $KV.envoy_private_projects.PRIV",
		}, want)
	})
}

// Dispatch can read and write keys, but cannot create or update the bucket's stream.
func TestThePrivateProjectsWriteHoldsReadsAndKeyWritesButNoStreamChanges(t *testing.T) {
	t.Parallel()
	write := natsgrant.PrivateProjectsWrite()
	require.Equal(t, []string{
		"$JS.API.STREAM.INFO.KV_envoy_private_projects",
		"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
		"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.>",
		"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>",
		"$JS.FC.KV_envoy_private_projects.>",
		"$KV.envoy_private_projects.>",
	}, write)
	for _, subject := range privateProjectsReads {
		require.Contains(t, write, subject, "Dispatch's write of the bucket lacks the read %s", subject)
	}
	require.Empty(t, collisions(natsgrant.Permissions{Publish: write}, privateProjectsWrites[:2]), "Dispatch must not create or update the stream")
}

// Static serving grants do not reach the bucket. The topology service and the held operator, which
// makes every row of the topology table, may configure its stream, and broad inspection or operator
// grants reach the calls named below, but none reads a key.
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
		"Measure()": everyStreamsInfo,
		"JSRead()":  everyStreamsInfo,
		"Operator(held)": {
			"$JS.API.STREAM.INFO.KV_envoy_private_projects collides with $JS.API.STREAM.INFO.KV_envoy_private_projects",
			"$JS.API.STREAM.CREATE.KV_envoy_private_projects collides with $JS.API.STREAM.CREATE.KV_envoy_private_projects",
			"$JS.API.STREAM.UPDATE.KV_envoy_private_projects collides with $JS.API.STREAM.UPDATE.KV_envoy_private_projects",
			"$JS.API.CONSUMER.DELETE.*.* collides with $JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>",
		},
		"Topology()": {
			"$JS.API.STREAM.INFO.KV_envoy_private_projects collides with $JS.API.STREAM.INFO.KV_envoy_private_projects",
			"$JS.API.STREAM.CREATE.KV_envoy_private_projects collides with $JS.API.STREAM.CREATE.KV_envoy_private_projects",
			"$JS.API.STREAM.UPDATE.KV_envoy_private_projects collides with $JS.API.STREAM.UPDATE.KV_envoy_private_projects",
		},
	}, got)
	t.Run("control: the writer reaches every read and a key write", func(t *testing.T) {
		grant := natsgrant.Permissions{Publish: natsgrant.PrivateProjectsWrite()}
		for _, subject := range append(append([]string{}, privateProjectsReads...), privateProjectsWrites[2]) {
			require.NotEmpty(t, collisions(grant, []string{subject}), "the write set does not reach %s", subject)
		}
	})
}
