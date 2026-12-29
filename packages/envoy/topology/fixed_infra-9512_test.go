package topology_test

import (
	"strings"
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

func TestTheMarkStoreStartsAtADrawnNumber(t *testing.T) {
	for drawn, want := range map[string]uint64{
		"\x00\x00\x00\x00\x00\x00\x00\x00": 1, "\x00\x10\x00\x00\x00\x00\x00\x06": 7, "\xff\xff\xff\xff\xff\xff\xff\xff": topology.FirstMarkNumberMax,
	} {
		number, err := topology.FirstMarkNumber(strings.NewReader(drawn))
		require.NoError(t, err)
		require.Equal(t, want, number)
		store, err := topology.SessionMarks("identity", number)
		require.NoError(t, err)
		require.Equal(t, number, store.Stream.FirstSeq)
	}
	_, err := topology.FirstMarkNumber(strings.NewReader("short"))
	require.Error(t, err)
	for _, number := range []uint64{0, topology.FirstMarkNumberMax + 1} {
		_, err := topology.SessionMarks("identity", number)
		require.Error(t, err)
	}
}

func TestTenTimesTodaysMarksFillAtMostHalfOfTheStore(t *testing.T) {
	store, err := topology.SessionMarks("identity", 1)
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
	store, err := topology.SessionMarks("identity", 1)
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

func TestEachOwnerReadsItsOwnKeysAlone(t *testing.T) {
	store, err := topology.SessionMarks("identity", 1, "alpha", "beta")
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
	_, err = topology.SessionMarks("identity", 1, "alpha", "*")
	require.Error(t, err)
	_, err = topology.SessionMarks("no\nidentity", 1)
	require.Error(t, err, "no owner could name this store in its complete key")
}
