package topology_test

import (
	"encoding/json"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func TestApplyReadersLeavesTheUnownedStreamsConfigurationUntouched(t *testing.T) {
	h := startHub(t)
	_, err := h.admin.AddStream(&nats.StreamConfig{Name: "FIXED", Subjects: []string{"fixture.>"}, Replicas: 3, Storage: nats.FileStorage, MaxMsgs: 200, Metadata: map[string]string{"fixture": "keep"}})
	require.NoError(t, err)
	testnats.AwaitStreamCopies(t, h.admin, "FIXED", 3)
	config := func() []byte {
		t.Helper()
		answer, err := h.api.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO.FIXED", nil)
		require.NoError(t, err)
		var body struct {
			Config json.RawMessage `json:"config"`
		}
		require.NoError(t, json.Unmarshal(answer.Data, &body))
		return body.Config
	}
	before := config()
	readers := []topology.OwnerReader{{Stream: "FIXED", Consumer: topology.Consumer{Config: nats.ConsumerConfig{Durable: "fixed", AckPolicy: nats.AckNonePolicy, DeliverPolicy: nats.DeliverAllPolicy, ReplayPolicy: nats.ReplayInstantPolicy}}}}
	differences, err := reconcile.CheckReaders(testwait.Context(t), h.api, readers)
	require.NoError(t, err)
	require.Equal(t, []reconcile.Difference{{Stream: "FIXED", Consumer: "fixed"}}, differences)
	changes, err := reconcile.ApplyReaders(testwait.Context(t), h.api, readers)
	require.NoError(t, err)
	require.Equal(t, []reconcile.Change{{Stream: "FIXED", Consumer: "fixed"}}, changes)
	require.Equal(t, before, config())
	differences, err = reconcile.CheckReaders(testwait.Context(t), h.api, readers)
	require.NoError(t, err)
	require.Empty(t, differences)
	readers[0].Consumer.Config.FilterSubject = "fixture.selected"
	changes, err = reconcile.ApplyReaders(testwait.Context(t), h.api, readers)
	require.NoError(t, err)
	require.NotEmpty(t, changes)
	info, err := h.admin.ConsumerInfo("FIXED", "fixed", nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.Equal(t, "fixture.selected", info.Config.FilterSubject)
	readers[0].Consumer.Config.AckPolicy = nats.AckExplicitPolicy
	_, err = reconcile.ApplyReaders(testwait.Context(t), h.api, readers)
	var refusal *reconcile.Refusal
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, before, config())
	_, err = reconcile.ApplyReaders(testwait.Context(t), h.api, []topology.OwnerReader{{Stream: "MISSING", Consumer: readers[0].Consumer}})
	require.Error(t, err)
}
