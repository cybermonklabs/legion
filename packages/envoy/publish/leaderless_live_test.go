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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/publish"
)

const leaderlessReadWait = 2 * time.Second

func TestAnAgentInputRowToAStreamWithNoLeaderIsAnOutageThatTheSameRowOutlives(t *testing.T) {
	t.Parallel()
	outlivesNoLeader(t, agentInputLane)
}

func TestAStateRowToAStreamWithNoLeaderIsAnOutageThatTheSameRowOutlives(t *testing.T) {
	t.Parallel()
	outlivesNoLeader(t, stateLane)
}

func outlivesNoLeader(t *testing.T, l lane) {
	t.Helper()
	r := startRig(t)
	subjects := l.subjects(t, token)
	r.createStream(t, nil, subjects...)
	// The lane's subjects are captured by one pattern of the stream, so a member with no
	// interest in the first has none in the others.
	kept, stopped := r.holdWithoutLeader(t, subjects[0])
	p, _ := publisher(t, r.daemon(t, kept))
	var rows []row
	for _, subject := range subjects {
		rows = append(rows, newRow(t, subject, keyOf("INFRA:leaderless", subject)))
	}

	for _, row := range rows {
		_, err := row.stored(r.ctx, p)
		requireOutage(t, err, publish.ReasonNoLeader)
		require.ErrorIs(t, err, jetstream.ErrNoStreamResponse)
	}

	for _, member := range stopped {
		r.cluster.Servers[member].Start(t)
	}
	r.cluster.AwaitReady(t)
	for _, subject := range subjects {
		r.cluster.AwaitStream(t, bus.Stream, subject)
	}
	for _, row := range rows {
		again, err := row.stored(r.ctx, p)
		require.NoError(t, err)
		require.Equal(t, publish.ResultStored, again.Result, row.subject)
	}
}

func (r *rig) holdWithoutLeader(t *testing.T, subject string) (kept int, stopped []int) {
	t.Helper()
	info := testnats.AwaitSettledStream(t, r.cluster.JetStream(t), bus.Stream)
	members := []int{r.cluster.Member(info.Cluster.Leader)}
	for _, peer := range info.Cluster.Replicas {
		members = append(members, r.cluster.Member(peer.Name))
	}
	require.Len(t, members, 3, "the stream's copies")
	require.NotContains(t, members, -1, "the stream's copies %v", members)
	stopped, kept = members[:2], members[2]
	for _, member := range stopped {
		r.cluster.Servers[member].Stop(t)
	}
	conn, err := testnats.ConnectSeed(t, r.cluster.Servers[kept].URL(), "")
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	name := r.cluster.Name(kept)
	testwait.Until(t, "the copy of the stream on member "+name+" to answer a read naming no leader, with no interest in "+subject, func() (string, bool) {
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
		routed := !slices.Contains(r.cluster.WithoutInterest(subject), name)
		return fmt.Sprintf("leader %q, interest in the subject %t", cluster.Leader, routed), cluster.Leader == "" && !routed
	})
	return kept, stopped
}
