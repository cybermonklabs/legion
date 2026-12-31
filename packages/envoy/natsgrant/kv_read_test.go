package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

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
