package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// KVRead admits each call of a read of one session's keys and nothing that writes the bucket or
// reads it another way. Its entries admit the bucket's stream info, the create of a consumer
// filtered to one session's keys, that consumer's flow-control replies and its delete, as nats.go
// spells each (one consumer name of its own, the flow-control reply's sequence token). No entry
// collides, by nats-server's own rule for two subjects one literal subject could both match
// (SubjectsCollide), with a write of a key, a create, update, delete or purge of the stream, a
// direct or stored-message get, a durable consumer, a consumer create with no filter, a pull, an
// acknowledgement, or a call on another bucket; the entries admit no create filtered to the whole
// bucket; and none names a system subject. The control is a grant of the whole JetStream API, which
// collides with each of those JetStream calls.
func TestKVReadAdmitsTheReadOfOneSessionsKeysAndNoWrite(t *testing.T) {
	read := natsgrant.KVRead("envoy_presence")
	for _, call := range []string{
		"$JS.API.STREAM.INFO.KV_envoy_presence",
		"$JS.API.CONSUMER.CREATE.KV_envoy_presence.Kp3xQ9mZ.$KV.envoy_presence.ses_a.*",
		"$JS.FC.KV_envoy_presence.Kp3xQ9mZ.12",
		"$JS.API.CONSUMER.DELETE.KV_envoy_presence.Kp3xQ9mZ",
	} {
		require.True(t, admits(read, call), "KVRead does not admit %s", call)
	}
	require.False(t, admits(read, "$JS.API.CONSUMER.CREATE.KV_envoy_presence.Kp3xQ9mZ.$KV.envoy_presence.>"),
		"KVRead admits a consumer filtered to every key of the bucket")
	forbidden := []string{
		"$KV.envoy_presence.>",
		"$JS.API.STREAM.CREATE.KV_envoy_presence",
		"$JS.API.STREAM.UPDATE.KV_envoy_presence",
		"$JS.API.STREAM.DELETE.KV_envoy_presence",
		"$JS.API.STREAM.PURGE.KV_envoy_presence",
		"$JS.API.DIRECT.GET.KV_envoy_presence",
		"$JS.API.DIRECT.GET.KV_envoy_presence.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_presence",
		"$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_presence.*",
		"$JS.API.CONSUMER.CREATE.KV_envoy_presence.*",
		"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_presence.*",
		"$JS.ACK.KV_envoy_presence.>",
		"$KV.envoy_session_positions.>",
		"$JS.API.STREAM.INFO.KV_envoy_session_positions",
		"$JS.API.CONSUMER.CREATE.KV_envoy_session_positions.>",
	}
	require.Empty(t, collisions(natsgrant.Permissions{Publish: read}, forbidden), "KVRead publishes a write or another read")
	requireTheWholeJetStreamAPICollides(t, forbidden)
	entry, found := natsgrant.NamesSystemSubject(natsgrant.Permissions{Publish: read, Subscribe: []string{"_INBOX.>"}})
	require.False(t, found, "KVRead names %q", entry)
}
