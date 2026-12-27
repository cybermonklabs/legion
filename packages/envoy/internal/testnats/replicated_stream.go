//go:build unix

package testnats

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// MoveStreamLeader makes member i the leader of stream, a stream of more than one copy on the
// cluster, and returns once the stream reports member i as its leader with every copy current. It
// asks the leader to step down with member i preferred ($JS.API.STREAM.LEADER.STEPDOWN with a
// placement), and asks again while another member leads: the stream's group elects the preferred
// member when it can, and an election lost to another member is asked again. Each read and each
// ask waits readWait for its answer, as awaitInfo's reads do, so one sent across a leader change
// that draws no answer is sent again.
func (c *Cluster) MoveStreamLeader(t testing.TB, stream string, i int) {
	t.Helper()
	conn := Connect(t, c.URL())
	defer conn.Close()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	want := c.Name(i)
	request := stepDownRequest(t, want)
	awaitInfo(t, fmt.Sprintf("stream %s to be led by %s with every copy current", stream, want),
		func() (*natsgo.StreamInfo, error) {
			info, err := js.StreamInfo(stream, natsgo.MaxWait(readWait))
			if err != nil || info.Cluster == nil || info.Cluster.Leader == want || info.Cluster.Leader == "" {
				return info, err
			}
			return info, askStepDown(conn, stream, info.Cluster.Leader, request, readWait)
		},
		func(info *natsgo.StreamInfo) bool {
			return info.Cluster != nil && info.Cluster.Leader == want && settled(info.Cluster, info.Config.Replicas)
		},
		describeStream)
}

// MoveAgreedStreamLeader moves the leader of the global account's stream to member i, and waits
// until the running members agree that member i leads it with every copy current and member i
// serves it (AwaitAgreedStreamLeader), so it needs a replicated stream with every member running.
// It reads each member's own state rather than STREAM.INFO, which draws no answer while the stream
// elects a leader. A step-down request reaches whichever member leads when it lands, so it is sent
// only to a leader the members agree on, and again only once another member leads or two seconds
// passed with no change.
func (c *Cluster) MoveAgreedStreamLeader(t testing.TB, stream string, i int) {
	t.Helper()
	conn := Connect(t, c.URL())
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	want := c.Name(i)
	request := stepDownRequest(t, want)
	var askedMember int
	var askedAt time.Time
	end := boundOf(t)
	until(t, end, fmt.Sprintf("the running members to agree that %s leads stream %s, serving it with every copy current", want, stream),
		func() (streamLead, bool) {
			lead := c.agreedLead(stream)
			if lead.err != nil {
				return lead, false
			}
			if lead.member == i {
				lead = c.serving(js, stream, lead, end)
				return lead, lead.err == nil
			}
			if lead.member != askedMember || time.Since(askedAt) > stepDownRetry {
				wait, left := end.requestWait(stepDownWait)
				if !left {
					return lead, false
				}
				askedMember, askedAt = lead.member, time.Now()
				lead.err = askStepDown(conn, stream, c.Name(lead.member), request, wait)
			}
			return lead, false
		})
}

const (
	stepDownWait  = time.Second
	stepDownRetry = 2 * time.Second
)

func stepDownRequest(t testing.TB, preferred string) []byte {
	t.Helper()
	request, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": preferred}})
	if err != nil {
		t.Fatalf("encode the step-down request: %v", err)
	}
	return request
}

func askStepDown(conn *natsgo.Conn, stream, leader string, request []byte, wait time.Duration) error {
	if _, err := conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, request, wait); err != nil {
		return fmt.Errorf("ask %s to step down: %w", leader, err)
	}
	return nil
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
		c.appliedTo(t, end, stream, group, i, led.Committed)
	}
}

// AwaitMemberApplied waits until member i has applied every entry of the global account's stream
// that it had committed when the wait began, or until it stops. A leader acknowledges a write
// before it finishes applying the write's entry, and until then it refuses a conditional write on
// that subject without reading the subject's last sequence.
func (c *Cluster) AwaitMemberApplied(t testing.TB, stream string, i int) {
	t.Helper()
	srv := c.Servers[i].natsServer()
	if srv == nil {
		t.Fatalf("%s is stopped, so it applies nothing of stream %s", c.Name(i), stream)
	}
	detail, held, err := ownStream(srv, natsserver.DEFAULT_GLOBAL_ACCOUNT, stream)
	if err != nil || !held || detail.Cluster == nil || detail.Cluster.RaftGroup == "" {
		t.Fatalf("%s's own state of stream %s names no Raft group: held %t, %v", c.Name(i), stream, held, err)
	}
	group := detail.Cluster.RaftGroup
	g := c.raftGroup(i, group)
	if g == nil {
		t.Fatalf("%s lists no Raft group %s of stream %s", c.Name(i), group, stream)
	}
	c.appliedTo(t, boundOf(t), stream, group, i, g.Committed)
}

func (c *Cluster) appliedTo(t testing.TB, end waitEnd, stream, group string, i int, index uint64) {
	t.Helper()
	until(t, end, fmt.Sprintf("member %s to apply stream %s's entries up to %d", c.Name(i), stream, index), func() (string, bool) {
		g := c.raftGroup(i, group)
		reading := fmt.Sprintf("member %s lists no Raft group %s", c.Name(i), group)
		if g != nil {
			reading = fmt.Sprintf("%+v", *g)
		}
		return reading, c.Servers[i].natsServer() == nil || g != nil && g.Applied >= index
	})
}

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
