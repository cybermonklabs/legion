package topology_test

import (
	"maps"
	"slices"
	"strconv"
	"strings"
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
	rowHeaderBytes            = conditionHeaderBytes + len("Nats-TTL: 144h\r\n")
	markEndHeaderBytes        = ownerConditionHeaderBytes + len("KV-Operation: DEL\r\n") + len("Nats-TTL: 1h\r\n")
)

func storedRecordBytes(subject, header, data int) int {
	return 22 + subject + 4 + header + data + 8
}

func TestFanoutRows(t *testing.T) {
	t.Parallel()
	state := rowNamed(t, "KV_"+native.FanoutBucket)
	settings := state.Config()
	type form struct {
		name                         string
		count, subject, header, body int
	}
	forms := []form{
		{"row", 170_440, native.FanoutRowSubjectMaxBytes, rowHeaderBytes, native.FanoutRowMaxBytes},
		{"behind mark", 85_220, native.FanoutBehindSubjectMaxBytes, ownerConditionHeaderBytes, native.FanoutBehindMaxBytes},
		{"end of a behind mark", 0, native.FanoutBehindSubjectMaxBytes, markEndHeaderBytes, 0},
		{"place", native.FanoutSlices, native.FanoutPlaceSubjectMaxBytes, ownerConditionHeaderBytes, native.FanoutPlaceMaxBytes},
		{"owner", native.FanoutSlices, native.FanoutOwnerSubjectMaxBytes, conditionHeaderBytes, native.FanoutOwnerMaxBytes},
		{"sign", native.FanoutSlices, native.FanoutSignSubjectMaxBytes, ownerConditionHeaderBytes, native.FanoutSignMaxBytes},
		{"loss", 2, native.FanoutLossSubjectMaxBytes, conditionHeaderBytes, native.FanoutLossMaxBytes},
	}

	t.Run("settings", func(t *testing.T) {
		require.True(t, settings.AllowMsgTTL, "a row and the end of a behind mark name their time to live")
		require.Equal(t, []string{"$KV.envoy_fanout.>"}, settings.Subjects)
		require.Equal(t, int64(1), settings.MaxMsgsPerSubject)
		require.False(t, settings.AllowRollup, "a roll-up can remove another key")
		require.True(t, settings.DenyDelete)
		require.False(t, settings.DenyPurge)
		require.True(t, settings.AllowDirect, "the operator reads a sign by a direct get")
		require.Equal(t, nats.DiscardNew, settings.Discard)
		require.Zero(t, settings.MaxAge)
		require.Equal(t, nats.FileStorage, settings.Storage)
		require.Equal(t, 3, settings.Replicas)
		require.NotContains(t, settings.Metadata, consumernames.StreamIdentityMetadataKey, "whoever makes the store gives its identity")
	})

	t.Run("largest-message", func(t *testing.T) {
		require.Equal(t, len(`Nats-Request-Info: {"acc":"CATCHUP_STORE","rtt":9223372036854775807}`+"\r\n"), topology.RequestInfoHeaderMaxBytes)
		largest := 0
		for _, f := range forms {
			largest = max(largest, f.header+topology.RequestInfoHeaderMaxBytes+f.body)
		}
		require.EqualValues(t, largest, settings.MaxMsgSize)
	})

	t.Run("stock", func(t *testing.T) {
		stock := int64(0)
		for _, f := range forms {
			record := storedRecordBytes(f.subject, f.header, f.body)
			t.Logf("%s: subject %d, header %d, body %d, stored %d B, %d at ten times", f.name, f.subject, f.header, f.body, record, f.count)
			stock += int64(f.count) * int64(record)
		}
		require.Equal(t, (2*stock+1<<20-1)>>20<<20, settings.MaxBytes, "twice the %d B of every key at its largest, in whole MiB", stock)
	})

	t.Run("liveness", func(t *testing.T) {
		row := rowNamed(t, "KV_"+topology.FanoutLivenessBucket)
		settings := row.Config()
		require.Equal(t, 7*time.Second, settings.MaxAge)
		require.Equal(t, int64(1), settings.MaxMsgsPerSubject)
		require.Equal(t, nats.FileStorage, settings.Storage)
		require.Equal(t, 3, settings.Replicas)
		require.Empty(t, row.Consumers)
		require.NotContains(t, settings.Metadata, consumernames.StreamIdentityMetadataKey)
		subject := len("$KV."+topology.FanoutLivenessBucket+".") + native.FanoutProcessMaxBytes
		key := storedRecordBytes(subject, conditionHeaderBytes+len("KV-Operation: DEL\r\n"), native.FanoutOwnerMaxBytes)
		require.LessOrEqual(t, int64(1_000*key), settings.MaxBytes, "the keys of 1,000 processes")
	})

	t.Run("readers", func(t *testing.T) {
		want := map[string][]string{}
		for slice := range native.FanoutSlices {
			n := strconv.Itoa(slice)
			var ofRows []string
			for _, key := range []func(int, string) (string, error){native.FanoutRowKey, native.FanoutBehindKey} {
				named, err := key(slice, "ses_example")
				require.NoError(t, err)
				ofRows = append(ofRows, "$KV.envoy_fanout."+strings.TrimSuffix(named, "ses_example")+">")
			}
			want["KV_envoy_fanout fanout-rows-"+n] = ofRows
			want["ENVOY_NOTIFICATIONS fanout-log-"+n] = nil
			want["ENVOY_NOTIFICATIONS fanout-oldlog-"+n] = nil
		}
		got := map[string][]string{}
		for _, reader := range topology.FanoutReaders() {
			config := reader.Consumer.Config
			name := reader.Stream + " " + config.Durable
			require.NotContains(t, got, name, "a reader declared twice")
			got[name] = config.FilterSubjects
			require.Equal(t, nats.ConsumerConfig{
				Durable:        config.Durable,
				DeliverPolicy:  nats.DeliverAllPolicy,
				AckPolicy:      nats.AckNonePolicy,
				ReplayPolicy:   nats.ReplayInstantPolicy,
				FilterSubjects: config.FilterSubjects,
			}, config, "%s can be set back to any number and never ends by itself", name)
		}
		require.Equal(t, want, got)
		declared := map[string]bool{}
		for _, store := range topology.Declared() {
			for _, consumer := range store.Consumers {
				if strings.HasPrefix(consumer.Config.Durable, "fanout-") {
					declared[store.Name()+" "+consumer.Config.Durable] = true
				}
			}
		}
		require.ElementsMatch(t, slices.Collect(maps.Keys(want)), slices.Collect(maps.Keys(declared)), "the readers on the table's rows")
	})
}
