package topology_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// KV_envoy_transfers' row holds one record for each session that moves, at most 96 KiB beside the
// header block of its conditional write and the line that its import adds, within 1 GiB.
func TestTheTransfersRowKeepsItsFixedSettings(t *testing.T) {
	t.Parallel()
	store := rowNamed(t, "KV_envoy_transfers")
	require.NotEmpty(t, store.Source)
	require.Empty(t, store.Consumers)
	require.True(t, store.CarriesStreamID())
	header := len("NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: \r\n\r\n") + 20 + topology.RequestInfoHeaderMaxBytes
	require.Equal(t, nats.StreamConfig{
		Name:              "KV_envoy_transfers",
		Subjects:          []string{"$KV.envoy_transfers.>"},
		Retention:         nats.LimitsPolicy,
		Discard:           nats.DiscardNew,
		Storage:           nats.FileStorage,
		Replicas:          3,
		MaxMsgsPerSubject: 1,
		MaxBytes:          1 << 30,
		MaxMsgSize:        int32(native.TransferMaxBytes + header),
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		Duplicates:        2 * time.Minute,
		AllowRollup:       true,
		AllowDirect:       true,
		DenyDelete:        true,
	}, store.Config())
	require.EqualValues(t, 98_445, store.Config().MaxMsgSize)
}
