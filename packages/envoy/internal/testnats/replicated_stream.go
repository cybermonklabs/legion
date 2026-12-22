//go:build unix

package testnats

import (
	"encoding/json"
	"fmt"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// MoveStreamLeader makes member i the leader of stream, a stream of more than one copy on the
// cluster, and returns once the stream reports member i as its leader with every copy current. It
// asks the leader to step down with member i preferred ($JS.API.STREAM.LEADER.STEPDOWN with a
// placement), and asks again while another member leads: the stream's group elects the preferred
// member when it can, and an election lost to another member is asked again. Each read and each
// ask waits readWait for its answer, as awaitInfo's reads do, so one sent across a leader change
// that draws no answer is sent again. A test moves a stream's leader to the member its client is
// connected to, so a write that client sends reaches the leader without a route.
func (c *Cluster) MoveStreamLeader(t testing.TB, stream string, i int) {
	t.Helper()
	conn := Connect(t, c.URL())
	defer conn.Close()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	want := c.Name(i)
	request, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": want}})
	if err != nil {
		t.Fatalf("encode the step-down request: %v", err)
	}
	awaitInfo(t, fmt.Sprintf("stream %s to be led by %s with every copy current", stream, want),
		func() (*natsgo.StreamInfo, error) {
			info, err := js.StreamInfo(stream, natsgo.MaxWait(readWait))
			if err != nil || info.Cluster == nil || info.Cluster.Leader == want || info.Cluster.Leader == "" {
				return info, err
			}
			if _, err := conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, request, readWait); err != nil {
				return info, fmt.Errorf("ask %s to step down: %w", info.Cluster.Leader, err)
			}
			return info, nil
		},
		func(info *natsgo.StreamInfo) bool {
			return info.Cluster != nil && info.Cluster.Leader == want && settled(info.Cluster, info.Config.Replicas)
		},
		describeStream)
}

// AwaitReplicated waits until every copy of stream, a stream of more than one copy on the cluster,
// has applied every write its leader has committed (awaitApplied), and fails the test when one has
// not by the end of a wait on a server's own fact (testDeadline). A test calls it between a write
// and a read of what the write left: the leader answers a write once a quorum holds it, and the
// direct get every bucket read sends may be answered by the copy outside that quorum, which then
// answers the record the write replaced.
func (c *Cluster) AwaitReplicated(t testing.TB, stream string) {
	t.Helper()
	info := AwaitSettledStream(t, c.JetStream(t), stream)
	leader := c.Member(info.Cluster.Leader)
	if leader < 0 {
		t.Fatalf("stream %s is led by %q, which is no member of the cluster", stream, info.Cluster.Leader)
	}
	c.awaitApplied(t, stream, info.Cluster.RaftGroup, leader)
}

// awaitApplied waits until every running member has applied, in stream's Raft group named group,
// every entry the group's leader, member leader, has committed, and fails the test when one has not
// by the end of a wait on a server's own fact (until, testDeadline, read once for every member),
// whose failure prints the member's Raft group as it last read it, or that the member listed no
// Raft group of that name.
// Any copy may answer a direct get, and the leader answers a write once a quorum holds it, so a
// copy outside that quorum can answer a read of a record the write replaced; once every copy has
// applied the write, none does. The stream is the global account's, as a stream of a cluster
// StartCluster started is: nats-server lists a stream's Raft group under the account that holds the
// stream (Server.Raftz).
func (c *Cluster) awaitApplied(t testing.TB, stream, group string, leader int) {
	t.Helper()
	raft := func(i int) *natsserver.RaftzGroup { return c.raftGroup(i, group) }
	led := raft(leader)
	if led == nil {
		t.Errorf("member %s holds no Raft group %s of stream %s", c.Name(leader), group, stream)
		return
	}
	end := boundOf(t)
	for i := range c.Servers {
		until(t, end, fmt.Sprintf("member %s to apply stream %s's entries up to %d", c.Name(i), stream, led.Committed), func() (string, bool) {
			g := raft(i)
			reading := fmt.Sprintf("member %s lists no Raft group %s", c.Name(i), group)
			if g != nil {
				reading = fmt.Sprintf("%+v", *g)
			}
			return reading, c.Servers[i].natsServer() == nil || g != nil && g.Applied >= led.Committed
		})
	}
}

// raftGroup is member i's copy of the Raft group named group of a stream of the global account,
// as the member lists it (Server.Raftz), or nil for a member that is not running or lists no such
// group.
func (c *Cluster) raftGroup(i int, group string) *natsserver.RaftzGroup {
	srv := c.Servers[i].natsServer()
	if srv == nil {
		return nil
	}
	status := srv.Raftz(&natsserver.RaftzOptions{AccountFilter: natsserver.DEFAULT_GLOBAL_ACCOUNT, GroupFilter: group})
	if status == nil {
		return nil
	}
	for _, groups := range *status {
		if g, ok := groups[group]; ok {
			return &g
		}
	}
	return nil
}
