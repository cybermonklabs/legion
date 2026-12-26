package topology_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/topology"
)

func TestSenderBudgetStoreAllowsRefillTTLWithoutDeleteMarkers(t *testing.T) {
	row := rowNamed(t, "KV_envoy_sender_budget")
	require.Equal(t, "envoy_sender_budget", topology.SenderBudgetBucket)
	config := row.Config()
	require.Equal(t, []string{"$KV.envoy_sender_budget.>"}, config.Subjects)
	require.Equal(t, int64(1), config.MaxMsgsPerSubject)
	require.Equal(t, nats.FileStorage, config.Storage)
	require.Equal(t, 3, config.Replicas)
	require.Zero(t, config.MaxAge)
	require.Equal(t, nats.DiscardNew, config.Discard)
	require.True(t, config.AllowMsgTTL)
	require.Equal(t, time.Duration(0), config.SubjectDeleteMarkerTTL)
	served, err := row.ServedConfig()
	require.NoError(t, err)
	require.False(t, served.AllowAtomicPublish)
	require.True(t, served.AllowMsgTTL)
	require.Zero(t, served.SubjectDeleteMarkerTTL)
}
