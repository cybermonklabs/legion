package topology_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestALeftoverStaysUnlessItsLeaderSaysThatItWasNeverUsed(t *testing.T) {
	t.Parallel()
	peers := []any{map[string]any{"name": "n2"}, map[string]any{"name": "n3"}}
	leader := map[string]any{"name": "hub", "leader": "n1", "leader_since": "2026-12-28T21:36:47Z", "replicas": peers}
	alone := map[string]any{"name": "hub", "leader": "n1"}
	for _, tc := range []struct {
		name          string
		stream        string
		streamCluster map[string]any
		readerCluster map[string]any
		want          error
		asksTheReader bool
	}{
		{name: "a member while the stream has no leader", stream: topology.LeftoverStream, streamCluster: map[string]any{"name": "hub", "replicas": peers}, want: bus.ErrNotFromLeader},
		{name: "a member that names itself alone", stream: topology.LeftoverStream, streamCluster: alone, readerCluster: alone, want: bus.ErrNotFromLeader},
		{name: "its reader from a member that names itself alone", stream: topology.LeftoverStream, streamCluster: leader, readerCluster: alone, want: bus.ErrNotFromLeader, asksTheReader: true},
		{name: "another stream", stream: "EXAMPLE_OTHER", streamCluster: leader, readerCluster: leader, want: bus.ErrOtherAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var asked []string
			conn := requestFunc(func(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
				asked = append(asked, subject)
				answer := map[string]any{"config": map[string]any{"name": tc.stream, "num_replicas": 3}, "cluster": tc.streamCluster}
				if strings.Contains(subject, ".CONSUMER.") {
					answer = map[string]any{"config": map[string]any{"durable_name": topology.LeftoverStreamReader}, "cluster": tc.readerCluster}
				}
				data, err := json.Marshal(answer)
				return &nats.Msg{Data: data}, err
			})
			line, err := reconcile.ClearLeftover(testwait.Context(t), conn, true)
			require.ErrorIs(t, err, tc.want)
			require.Empty(t, line)
			want := []string{"$JS.API.STREAM.INFO." + topology.LeftoverStream}
			if tc.asksTheReader {
				want = append(want, "$JS.API.CONSUMER.INFO."+topology.LeftoverStream+"."+topology.LeftoverStreamReader)
			}
			require.Equal(t, want, asked, "no delete is sent")
		})
	}
}
