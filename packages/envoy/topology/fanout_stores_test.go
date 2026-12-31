package topology_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	conditionHeaderBytes      = len("NATS/1.0\r\n\r\n") + len("Nats-Expected-Last-Subject-Sequence: \r\n") + 20
	ownerConditionHeaderBytes = conditionHeaderBytes + len("Nats-Expected-Last-Subject-Sequence-Subject: \r\n") + native.FanoutOwnerSubjectMaxBytes
	endHeaderBytes            = len("KV-Operation: DEL\r\n")
)

func ttlHeaderBytes(ttl string) int { return len("Nats-TTL: " + ttl + "\r\n") }

// The store of fan-out's rows keeps one value for each key and refuses each write that could remove
// another key: a roll-up and a message delete. A purge stays open, and a write may name its time to
// live, which a row (144 hours) and the end of a behind mark (one hour) do. It is a stream-form row on
// three servers' disks that ends nothing by age and declares no identity of its own, which the
// provisioning gives it when it makes the store.
func TestTheFanoutStoreKeepsOneValueForEachKey(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, "KV_"+native.FanoutBucket)
	require.NotNil(t, row.Stream, "the row of %s is a stream-form row", native.FanoutBucket)
	require.Nil(t, row.Bucket)
	settings := row.Stream
	require.Equal(t, []string{"$KV.envoy_fanout.>"}, settings.Subjects)
	require.Equal(t, int64(1), settings.MaxMsgsPerSubject)
	require.False(t, settings.AllowRollup)
	require.True(t, settings.DenyDelete)
	require.False(t, settings.DenyPurge)
	require.True(t, settings.AllowMsgTTL)
	require.True(t, settings.AllowDirect)
	require.Equal(t, nats.DiscardNew, settings.Discard)
	require.Equal(t, time.Duration(0), settings.MaxAge)
	require.Equal(t, nats.FileStorage, settings.Storage)
	require.Equal(t, 3, settings.Replicas)
	require.NotContains(t, settings.Metadata, consumernames.StreamIdentityMetadataKey)
}

// At ten times today's load the store holds each key at the stored size of its largest message
// (fileStoreMsgSizeRaw of nats-server v2.15.4): 170,440 rows newest.<slice>.<session>, since a row
// lives 144 hours; 85,220 behind marks or their end markers behind.<slice>.<session>; a place, an
// owner and a sign's note for each of the 8 slices; and 43,400 of INFRA-9512's answers
// mail.<owner>.<session>. Its largest message, a behind mark with the owner's condition, is the most
// one message of the store may hold.
func TestTenTimesTodaysFanoutKeysFitTheFanoutStore(t *testing.T) {
	t.Parallel()
	settings := rowNamed(t, "KV_"+native.FanoutBucket).Stream
	type form struct{ header, data int }
	behindMark := form{ownerConditionHeaderBytes, native.FanoutBehindMaxBytes}
	behindEnd := form{ownerConditionHeaderBytes + endHeaderBytes + ttlHeaderBytes("1h"), 0}
	var total int64
	for _, key := range []struct {
		name           string
		count, subject int
		forms          []form
	}{
		{"rows", 170_440, native.FanoutRowSubjectMaxBytes, []form{{conditionHeaderBytes + ttlHeaderBytes("144h"), native.FanoutRowMaxBytes}}},
		{"behind marks", 85_220, native.FanoutBehindSubjectMaxBytes, []form{behindMark, behindEnd}},
		{"places", native.FanoutSlices, native.FanoutPlaceSubjectMaxBytes, []form{{ownerConditionHeaderBytes, native.FanoutPlaceMaxBytes}}},
		{"owners", native.FanoutSlices, native.FanoutOwnerSubjectMaxBytes, []form{{conditionHeaderBytes, native.FanoutOwnerMaxBytes}}},
		{"signs", native.FanoutSlices, native.FanoutSignSubjectMaxBytes, []form{{ownerConditionHeaderBytes, native.FanoutSignMaxBytes}, {conditionHeaderBytes + endHeaderBytes, 0}}},
		{"mail answers", 43_400, native.FanoutMailSubjectMaxBytes, []form{{conditionHeaderBytes, native.AnswerMaxBytes}, {conditionHeaderBytes + endHeaderBytes, 0}}},
	} {
		largest := 0
		for _, f := range key.forms {
			require.LessOrEqual(t, int32(f.header+f.data), settings.MaxMsgSize, "a message of the %s", key.name)
			largest = max(largest, storedRecordBytes(key.subject, f.header, f.data))
		}
		t.Logf("%s: %d × %d B = %d B", key.name, key.count, largest, int64(key.count)*int64(largest))
		total += int64(key.count) * int64(largest)
	}
	t.Logf("all keys: %d B of %d B", total, settings.MaxBytes)
	require.LessOrEqual(t, total, settings.MaxBytes, "every key at its largest")
	require.Equal(t, int32(behindMark.header+behindMark.data), settings.MaxMsgSize, "the largest message is the store's limit for one")
}

// A process's liveness key ends 7 seconds after its last write, so a dead owner shows within about
// 8.35 seconds of its last write. The bucket keeps one value for each key, on three servers' disks,
// and its limit holds the key of each of 1,000 processes at once, each name as long as an owner's
// process and each value as long as an owner record, with a delete on its revision.
func TestAFanoutLivenessKeyEndsSevenSecondsAfterItsLastWrite(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, "KV_"+topology.FanoutLivenessBucket)
	require.NotNil(t, row.Bucket)
	settings := row.Config()
	require.Equal(t, 7*time.Second, settings.MaxAge)
	require.Equal(t, int64(1), settings.MaxMsgsPerSubject)
	require.Equal(t, nats.FileStorage, settings.Storage)
	require.Equal(t, 3, settings.Replicas)
	subject := len("$KV."+topology.FanoutLivenessBucket+".") + native.FanoutProcessMaxBytes
	largest := storedRecordBytes(subject, conditionHeaderBytes+endHeaderBytes, native.FanoutOwnerMaxBytes)
	require.LessOrEqual(t, int64(1_000*largest), settings.MaxBytes)
}

// Each of the 8 slices has three fixed readers, which provisioning makes and fan-out alone sets back,
// pulls from and moves: its log reader and its old-log reader of the whole log, ENVOY_NOTIFICATIONS,
// and its reader of its own rows and behind marks in envoy_fanout. The readers of rows stand in the row of
// envoy_fanout, and the readers of the log, whose row is not fan-out's, come from FanoutLogReaders.
// Each is a pull reader that confirms nothing and ends by no idle time, so fan-out sets it back to
// any number of the stream, and each has a name of its own.
func TestEachFanoutSliceHasItsThreeReaders(t *testing.T) {
	t.Parallel()
	rows := rowNamed(t, "KV_"+native.FanoutBucket).Consumers
	logs := topology.FanoutLogReaders()
	require.Len(t, rows, native.FanoutSlices)
	require.Len(t, logs, 2*native.FanoutSlices)
	want := map[string]string{}
	for slice := range native.FanoutSlices {
		number := strconv.Itoa(slice)
		require.Equal(t, "fanout-rows-"+number, topology.FanoutRowsReaderName(slice))
		require.Equal(t, "fanout-log-"+number, topology.FanoutLogReaderName(slice))
		require.Equal(t, "fanout-oldlog-"+number, topology.FanoutOldLogReaderName(slice))
		require.Equal(t, topology.FanoutRowsReaderName(slice), rows[slice].Config.Durable)
		require.Equal(t, []string{"$KV.envoy_fanout.newest." + number + ".>", "$KV.envoy_fanout.behind." + number + ".>"}, rows[slice].Config.FilterSubjects)
		want[topology.FanoutLogReaderName(slice)] = consumernames.NotificationStream
		want[topology.FanoutOldLogReaderName(slice)] = consumernames.NotificationStream
	}
	got := map[string]string{}
	for _, reader := range logs {
		require.Empty(t, reader.Consumer.Config.FilterSubject, "%s reads the whole log", reader.Consumer.Config.Durable)
		require.Empty(t, reader.Consumer.Config.FilterSubjects, "%s reads the whole log", reader.Consumer.Config.Durable)
		got[reader.Consumer.Config.Durable] = reader.Stream
	}
	require.Equal(t, want, got)
	all := append([]topology.Consumer{}, rows...)
	for _, reader := range logs {
		all = append(all, reader.Consumer)
	}
	for _, consumer := range all {
		config := consumer.Config
		require.Empty(t, config.DeliverSubject, "%s is a pull reader", config.Durable)
		require.Equal(t, nats.AckNonePolicy, config.AckPolicy, config.Durable)
		require.Equal(t, nats.DeliverAllPolicy, config.DeliverPolicy, config.Durable)
		require.Equal(t, nats.ReplayInstantPolicy, config.ReplayPolicy, config.Durable)
		require.Zero(t, config.InactiveThreshold, config.Durable)
		require.False(t, config.MemoryStorage, config.Durable)
		require.Equal(t, "dispatch://INFRA-8633", consumer.Owner, config.Durable)
	}
}
