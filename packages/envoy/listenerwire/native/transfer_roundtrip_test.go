//go:build natslive

package native_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each shared transfer vector, encoded through the Go type, is put under its key in an
// envoy_transfers bucket on a three-server cluster and read back byte-equal to the vector, under
// the subject $KV.envoy_transfers.<sid>, and decodes to the vector's record and to the transfer it
// was encoded from. Each refusal vector, put as its bytes and read back, is refused by the decoder.
func TestTransferVectorsRoundTripThroughEnvoyTransfers(t *testing.T) {
	var vectors struct {
		Valid   []recordVector  `json:"valid"`
		Refused []refusedVector `json:"refused"`
	}
	readVectors(t, "transfer", &vectors)
	atLeast(t, "transfers", len(vectors.Valid), 7)
	atLeast(t, "transfer refusals", len(vectors.Refused), 40)

	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: native.TransfersBucket, Replicas: 3})
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	ctx := testnats.Context(t)
	kv, err := js.KeyValue(ctx, native.TransfersBucket)
	require.NoError(t, err)
	// roundTrip puts value under key and returns the entry the bucket holds there once every copy
	// stores it.
	roundTrip := func(t *testing.T, key string, value []byte) jetstream.KeyValueEntry {
		t.Helper()
		revision, err := kv.Put(ctx, key, value)
		require.NoError(t, err)
		cluster.AwaitStreamStored(t, "$G", "KV_"+native.TransfersBucket, 3, revision)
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
			subject, err := native.TransferKeySubject(row.SID)
			require.NoError(t, err)
			require.Equal(t, "$KV."+native.TransfersBucket+"."+key, subject)
			entry := roundTrip(t, key, encoded)
			require.Equal(t, row.Value, string(entry.Value()), "the bytes read back")
			read, err := native.DecodeTransfer(entry.Value())
			require.NoError(t, err)
			require.Equal(t, fields(t, row.Record), transferFields(read))
			require.Equal(t, transfer, read)
		})
	}
	for _, row := range vectors.Refused {
		t.Run(row.Name, func(t *testing.T) {
			key, err := native.TransferKey("ses_refused")
			require.NoError(t, err)
			entry := roundTrip(t, key, []byte(row.Value))
			require.Equal(t, row.Value, string(entry.Value()), "the bytes read back")
			read, err := native.DecodeTransfer(entry.Value())
			require.Error(t, err, "DecodeTransfer read %+v", read)
		})
	}
}
