package topology_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func storedRecordBytes(subject, header, data int) int {
	return 22 + subject + 4 + header + data + 8
}

func TestTenTimesTodaysMarksFillAtMostHalfOfTheStore(t *testing.T) {
	store, err := topology.SessionMarks("identity")
	require.NoError(t, err)
	const header = "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 4611686018427387903\r\nNats-TTL: 259200s\r\n\r\n"
	subject := func(kind string, session int) int {
		return len("$KV."+topology.SessionMarksBucket+"."+kind+".") + native.MarkOwnerMaxBytes + session
	}
	mark := storedRecordBytes(subject(native.MarkKindMark, 1+native.NativeSessionIDMaxBytes), len(header), native.MarkMaxBytes)
	complete := storedRecordBytes(subject(native.MarkKindComplete, 0), len(header), native.CompleteMaxBytes)
	const owners = 100
	require.LessOrEqual(t, int64(topology.SessionMarksMaxKeys*mark+owners*complete), store.Stream.MaxBytes/2, "by fileStoreMsgSizeRaw of nats-server v2.15.4")
}

func TestTheMarkStoreRefusesWhatCouldRemoveAnotherKey(t *testing.T) {
	store, err := topology.SessionMarks("identity")
	require.NoError(t, err)
	settings := store.Stream
	require.Equal(t, "KV_"+topology.SessionMarksBucket, settings.Name)
	require.True(t, settings.DenyPurge)
	require.False(t, settings.AllowRollup)
	require.True(t, settings.AllowMsgTTL, "an end goes by itself")
	require.False(t, settings.DenyDelete, "the barrier of a hold leaves by a delete")
	require.Equal(t, nats.DiscardNew, settings.Discard)
	require.Equal(t, time.Duration(0), settings.MaxAge)
	require.Equal(t, int64(1), settings.MaxMsgsPerSubject)
}

// A message leaves a store that refuses a purge by a delete alone, so who removes one asks which stores
// refuse it: of the stores with declared settings that is the store of marks alone, and a bucket that no
// row declares refuses none.
func TestDeniesPurgeIsTheDeclaredSetting(t *testing.T) {
	require.True(t, topology.DeniesPurge("KV_envoy_session_marks"))
	for _, store := range topology.Declared() {
		require.Equal(t, store.Config().DenyPurge, topology.DeniesPurge(store.Name()), store.Name())
	}
	for _, store := range []string{"KV_legion_tasks", "KV_envoy_role_leases"} {
		require.False(t, topology.DeniesPurge(store), store)
	}
}

func TestEachOwnerReadsItsOwnKeysAlone(t *testing.T) {
	store, err := topology.SessionMarks("identity", "alpha", "beta")
	require.NoError(t, err)
	require.Len(t, store.Consumers, 2)
	readers, err := topology.OwnerReaders("identity", "beta")
	require.NoError(t, err)
	filters := map[string][]string{}
	for _, reader := range readers {
		config := reader.Consumer.Config
		require.Equal(t, topology.OwnerReaderName("beta"), config.Durable)
		require.Equal(t, nats.AckNonePolicy, config.AckPolicy)
		require.Zero(t, config.InactiveThreshold)
		filters[reader.Stream] = config.FilterSubjects
	}
	require.Equal(t, map[string][]string{
		"KV_envoy_session_marks":         {"$KV.envoy_session_marks.mark.beta.*", "$KV.envoy_session_marks.complete.beta"},
		"KV_envoy_fanout":                {"$KV.envoy_fanout.mail.beta.*"},
		"KV_" + bus.RoleSuccessionBucket: {"$KV." + bus.RoleSuccessionBucket + ".roles.beta.*"},
	}, filters)
	require.Equal(t, store.Consumers[1].Config, readers[0].Consumer.Config)
	require.Equal(t, store.Stream.Metadata, readers[0].Consumer.Config.Metadata, "the owner reads the store's identity on its reader")

	_, err = topology.OwnerReaders("identity", "no.owner")
	require.Error(t, err)
	_, err = topology.SessionMarks("identity", "alpha", "*")
	require.Error(t, err)
	_, err = topology.SessionMarks("no\nidentity")
	require.Error(t, err, "no owner could name this store in its complete key")
}
