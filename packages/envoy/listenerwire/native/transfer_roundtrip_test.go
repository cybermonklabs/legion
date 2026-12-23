//go:build natslive

package native_test

import (
	"bytes"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

// Each shared transfer vector, encoded through the Go type, is put under its key in an
// envoy_transfers bucket on a three-server cluster and read back byte-equal to the vector; the
// vector test holds those bytes to the vector's record and the key to its subject. A committed,
// open or activated state's topic keys are put beside it, each holding its followed subject, and
// read back to the subject its topic names. Each refusal vector, put as its bytes and read back, is
// refused by the decoder. A value of TransferMaxBytes, the largest legal activated state padded
// with the white space JSON allows, is stored and read back, and decodes; one byte more is
// refused.
func TestTransferVectorsRoundTripThroughEnvoyTransfers(t *testing.T) {
	vectors := readTransferVectors(t)

	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: subjectspec.TransfersBucket, Replicas: 3})
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	ctx := testnats.Context(t)
	kv, err := js.KeyValue(ctx, subjectspec.TransfersBucket)
	require.NoError(t, err)
	// roundTrip puts value under key and returns the entry the bucket holds there once every copy
	// stores it.
	roundTrip := func(t *testing.T, key string, value []byte) jetstream.KeyValueEntry {
		t.Helper()
		revision, err := kv.Put(ctx, key, value)
		require.NoError(t, err)
		cluster.AwaitStreamStored(t, "$G", "KV_"+subjectspec.TransfersBucket, 3, revision)
		entry, err := kv.Get(ctx, key)
		require.NoError(t, err)
		require.Equal(t, revision, entry.Revision(), "the entry under %s", key)
		return entry
	}

	for _, row := range vectors.Valid {
		t.Run(row.Name, func(t *testing.T) {
			transfer, err := native.DecodeTransfer([]byte(row.Value))
			require.NoError(t, err)
			encoded, err := native.EncodeTransfer(transfer)
			require.NoError(t, err)
			require.Equal(t, row.Value, string(encoded), "EncodeTransfer")
			key, err := native.TransferKey(row.SID)
			require.NoError(t, err)
			require.Equal(t, row.Key, key)
			entry := roundTrip(t, key, encoded)
			require.Equal(t, row.Value, string(entry.Value()), "the bytes read back")
			read, err := native.DecodeTransfer(entry.Value())
			require.NoError(t, err)
			require.Equal(t, transfer, read)
			for i, followed := range row.Followed {
				topic := transfer.Commit.Topics[i]
				topicKey, err := native.TransferTopicKey(transfer.SessionID, transfer.TransferID, topic)
				require.NoError(t, err)
				require.Equal(t, followed.Key, topicKey)
				entry := roundTrip(t, topicKey, []byte(followed.Subject))
				subject, err := native.DecodeTransferTopic(entry.Value(), topic)
				require.NoError(t, err)
				require.Equal(t, followed.Subject, subject, "the subject read back under %s", topicKey)
			}
		})
	}
	for _, row := range vectors.Refused {
		t.Run(row.Name, func(t *testing.T) {
			key, err := native.TransferKey("ses_refused")
			require.NoError(t, err)
			entry := roundTrip(t, key, row.body())
			require.Equal(t, row.body(), entry.Value(), "the bytes read back")
			read, err := native.DecodeTransfer(entry.Value())
			require.Error(t, err, "DecodeTransfer read %+v", read)
		})
	}
	t.Run("a value of TransferMaxBytes", func(t *testing.T) {
		largest := largestTransfer(t)
		largest.State, largest.RoleCut = native.TransferActivated, string(bytes.Repeat([]byte(`"`), native.TransferRoleCutMaxBytes))
		encoded, err := native.EncodeTransfer(largest)
		require.NoError(t, err)
		require.LessOrEqual(t, len(encoded), native.TransferMaxBytes)
		value := append(encoded, bytes.Repeat([]byte(" "), native.TransferMaxBytes-len(encoded))...)
		key, err := native.TransferKey(largest.SessionID)
		require.NoError(t, err)
		entry := roundTrip(t, key, value)
		require.Len(t, entry.Value(), native.TransferMaxBytes)
		read, err := native.DecodeTransfer(entry.Value())
		require.NoError(t, err)
		require.Equal(t, largest, read)
		_, err = native.DecodeTransfer(append(entry.Value(), ' '))
		require.Error(t, err, "a value one byte past TransferMaxBytes")
	})
}
