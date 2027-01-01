package topology_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func TestALeftoverStaysUnlessItsLeaderSaysThatItWasNeverUsed(t *testing.T) {
	t.Parallel()
	deletes := 0
	conn := requestFunc(func(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
		if strings.Contains(subject, ".DELETE.") {
			deletes++
		}
		answer := map[string]any{"config": map[string]any{"name": topology.LeftoverStream}}
		fromNoLeader(t, answer)
		data, err := json.Marshal(answer)
		return &nats.Msg{Data: data}, err
	})
	line, err := reconcile.ClearLeftover(testwait.Context(t), conn, true)
	require.ErrorIs(t, err, bus.ErrNotFromLeader)
	require.Empty(t, line)
	require.Zero(t, deletes)
}
