package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// KVRead admits the two calls of a read of one session's keys at the bucket's stream leader, and
// nothing that writes the bucket or reads a copy of it. Its entries are exactly the bucket's stream
// info and its stream message get. No entry collides, by nats-server's own rule for two subjects one
// literal subject could both match (SubjectsCollide), with a write of a key, a create, update,
// delete or purge of the stream, a direct get, which a copy behind the leader may answer, a
// consumer's create, durable or not, its flow control, its pull, its acknowledgements or its
// delete, since a consumer reads whichever copy holds it, or a call on another bucket; and none
// names a system subject. The control is a grant of the whole JetStream API, which collides with
// each of those JetStream calls.
func TestKVReadAdmitsTheReadOfOneSessionsKeysAndNoWrite(t *testing.T) {
	read := natsgrant.KVRead("envoy_presence")
	require.Equal(t, []string{
		"$JS.API.STREAM.INFO.KV_envoy_presence",
		"$JS.API.STREAM.MSG.GET.KV_envoy_presence",
	}, read)
	forbidden := []string{
		"$KV.envoy_presence.>",
		"$JS.API.STREAM.CREATE.KV_envoy_presence",
		"$JS.API.STREAM.UPDATE.KV_envoy_presence",
		"$JS.API.STREAM.DELETE.KV_envoy_presence",
		"$JS.API.STREAM.PURGE.KV_envoy_presence",
		"$JS.API.DIRECT.GET.KV_envoy_presence",
		"$JS.API.DIRECT.GET.KV_envoy_presence.>",
		"$JS.API.CONSUMER.CREATE.KV_envoy_presence.>",
		"$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_presence.*",
		"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_presence.*",
		"$JS.API.CONSUMER.DELETE.KV_envoy_presence.*",
		"$JS.FC.KV_envoy_presence.>",
		"$JS.ACK.KV_envoy_presence.>",
		"$KV.envoy_session_positions.>",
		"$JS.API.STREAM.INFO.KV_envoy_session_positions",
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_positions",
	}
	require.Empty(t, collisions(natsgrant.Permissions{Publish: read}, forbidden), "KVRead publishes a write or a read of a copy")
	requireTheWholeJetStreamAPICollides(t, forbidden)
	entry, found := natsgrant.NamesSystemSubject(natsgrant.Permissions{Publish: read, Subscribe: []string{"_INBOX.>"}})
	require.False(t, found, "KVRead names %q", entry)
}
