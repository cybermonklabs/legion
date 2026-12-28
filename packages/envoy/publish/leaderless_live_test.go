//go:build natslive

package publish_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/publish"
)

const leaderlessReadWait = 2 * time.Second

// A stream that has lost two of its three copies keeps its configuration and has no leader, so
// nothing takes a publish to it. Each of the daemon's subjects then answers the outage that a new
// leader ends. It catches a "no responders" answer that counts as a refusal, which would drop rows
// for as long as an election lasts.
func TestARowToAStreamWithNoLeaderIsAnOutage(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	subjects := slices.Concat(stateLane.subjects(t, token), agentInputLane.subjects(t, token))
	r.createStream(t, nil, subjects...)
	p, _ := publisher(t, r.daemon(t, r.holdWithoutLeader(t, subjects)))
	for _, subject := range subjects {
		_, err := newRow(t, subject, keyOf("INFRA:leaderless", subject)).stored(r.ctx, p)
		requireOutage(t, err, publish.ReasonNoLeader)
		require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
	}
}

func (r *rig) holdWithoutLeader(t *testing.T, subjects []string) (kept int) {
	t.Helper()
	info := testnats.AwaitSettledStream(t, r.cluster.JetStream(t), bus.Stream)
	members := []int{r.cluster.Member(info.Cluster.Leader)}
	for _, peer := range info.Cluster.Replicas {
		members = append(members, r.cluster.Member(peer.Name))
	}
	require.Len(t, members, 3, "the stream's copies")
	require.NotContains(t, members, -1, "the stream's copies %v", members)
	kept = members[2]
	for _, member := range members[:2] {
		r.cluster.Servers[member].Stop(t)
	}
	conn, err := testnats.ConnectSeed(t, r.cluster.Servers[kept].URL(), "")
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	name := r.cluster.Name(kept)
	testwait.Until(t, "the copy of the stream on member "+name+" to answer a read naming no leader, with no interest in a subject of the daemon's", func() (string, bool) {
		read, cancel := context.WithTimeout(r.ctx, leaderlessReadWait)
		defer cancel()
		stream, err := js.Stream(read, bus.Stream)
		if err != nil {
			return err.Error(), false
		}
		cluster := stream.CachedInfo().Cluster
		if cluster == nil {
			return "a read naming no cluster", false
		}
		routed := slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool {
			return slices.Contains(r.cluster.WithoutInterest(subject), name)
		})
		return fmt.Sprintf("leader %q, interest in %q", cluster.Leader, routed), cluster.Leader == "" && len(routed) == 0
	})
	return kept
}
