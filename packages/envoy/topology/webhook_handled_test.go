package topology_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestWebhookHandledFitsTheMeasuredPeakFor72Hours(t *testing.T) {
	t.Parallel()
	cluster := testnats.FileStoreLimit(30<<30).StartCluster(t, 3)
	js := cluster.JetStream(t)
	row := rowNamed(t, "KV_envoy_webhook_handled")
	config := row.Config()
	info, err := js.AddStream(&config)
	require.NoError(t, err)
	require.Equal(t, nats.DiscardNew, info.Config.Discard)
	require.Equal(t, nats.FileStorage, info.Config.Storage)
	require.Equal(t, 72*time.Hour, info.Config.MaxAge)
	require.EqualValues(t, 1, info.Config.MaxMsgsPerSubject)
	require.Equal(t, 3, info.Config.Replicas)
	require.Len(t, info.Cluster.Replicas, 2)

	const peakWithBurst = 71*395_451 + 1080*3600
	const bytesAtPeak = (362 + 220) * peakWithBurst
	require.GreaterOrEqual(t, info.Config.MaxBytes, int64((bytesAtPeak*10+6)/7), "the provisioned cap must hold delivery and readiness records at the observed peak with headroom")
	require.NotNil(t, row.Limit)

	for _, server := range cluster.Servers {
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.MonitorURL()+"/jsz", nil)
			require.NoError(c, err)
			response, err := http.DefaultClient.Do(req)
			require.NoError(c, err)
			defer response.Body.Close()
			require.Equal(c, http.StatusOK, response.StatusCode)
			var stats struct {
				Reserved int64 `json:"reserved_storage"`
			}
			require.NoError(c, json.NewDecoder(response.Body).Decode(&stats))
			require.Equal(c, info.Config.MaxBytes, stats.Reserved, "%s's file reservation", server.Name())
		}, time.Second, 10*time.Millisecond)
		t.Logf("%s reserved %d bytes", server.Name(), info.Config.MaxBytes)
	}
}

func TestWebhookHandledRefusesNewKeysAtCapacityAndKeepsExistingKeys(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	js := cluster.JetStream(t)
	config := rowNamed(t, "KV_envoy_webhook_handled").Config()
	capped := config
	config.MaxBytes = -1
	uncapped, err := js.AddStream(&config)
	require.NoError(t, err)
	kv, err := bus.OpenKeyValue(t.Context(), conn, js, "envoy_webhook_handled")
	require.NoError(t, err)
	oldKey, newKey := "old.key", "new.key"
	oldRevision, err := kv.UpdateWithin(t.Context(), oldKey, []byte("old value"), 0)
	require.NoError(t, err)
	newValue := strings.Repeat("a", 256)
	newRevision, err := kv.UpdateWithin(t.Context(), newKey, []byte(newValue), 0)
	require.NoError(t, err)

	upgraded, err := js.UpdateStream(&capped)
	require.NoError(t, err)
	require.Equal(t, uncapped.Created, upgraded.Created)
	require.Equal(t, capped.MaxBytes, upgraded.Config.MaxBytes)
	require.EqualValues(t, 2, upgraded.State.Msgs)

	config.MaxBytes = int64(handledStreamState(t, js).Bytes)
	info, err := js.UpdateStream(&config)
	require.NoError(t, err)
	require.Equal(t, uncapped.Created, info.Created)
	require.Equal(t, config.MaxBytes, info.Config.MaxBytes)
	require.EqualValues(t, 2, info.State.Msgs, "installing a cap that fits keeps both records")
	_, err = kv.UpdateWithin(t.Context(), "third.key", []byte("third value"), 0)
	var api *nats.APIError
	require.ErrorAs(t, err, &api)
	require.EqualValues(t, 10077, api.ErrorCode, api.Description)
	kept, err := kv.GetFromLeader(t.Context(), oldKey)
	require.NoError(t, err)
	require.Equal(t, oldRevision, kept.Revision())
	require.Equal(t, "old value", string(kept.Value()))

	_, err = kv.UpdateWithin(t.Context(), newKey, []byte("shorter value"), newRevision)
	require.ErrorAs(t, err, &api)
	require.EqualValues(t, 10077, api.ErrorCode, api.Description)
	unchanged, err := kv.GetFromLeader(t.Context(), newKey)
	require.NoError(t, err)
	require.Equal(t, newRevision, unchanged.Revision())
	require.Equal(t, newValue, string(unchanged.Value()))

	config.MaxBytes += 1024
	_, err = js.UpdateStream(&config)
	require.NoError(t, err)

	updated, err := kv.UpdateWithin(t.Context(), newKey, []byte("shorter value"), newRevision)
	require.NoError(t, err)
	require.Greater(t, updated, newRevision)
	require.EqualValues(t, 2, handledStreamState(t, js).Msgs)
}

func handledStreamState(t *testing.T, js nats.JetStreamContext) nats.StreamState {
	t.Helper()
	info, err := js.StreamInfo("KV_envoy_webhook_handled")
	require.NoError(t, err)
	return info.State
}
