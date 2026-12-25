//go:build odatrace

package testnats

import (
	"fmt"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

var servesOnceElected = map[string]string{
	"2.10.29": "its Raft node leads (raft.Leader) from the moment it is elected, the state that names it leader in each member's Jsz, so a member every view names leader already leads the stream in its own state and answers a $JS.API.STREAM.MSG.GET of the last sequence it stores: a leader every view names that does not serve does not arise",
}

const unservedSpan = 3 * time.Second

type helperReturn struct {
	helper string
	seq    uint64
}

func (r helperReturn) String() string {
	if r.helper == "AwaitAgreedStreamLeader" {
		return fmt.Sprintf("AwaitAgreedStreamLeader answered sequence %d", r.seq)
	}
	return r.helper + " returned"
}

// The leader is elected holding a write its stopped peer never stored, so the entry commits only in
// its own term, and the hold of its apply keeps 2.15.4's Raft leaderState false: every member names
// it leader with every copy current, and it neither leads the stream in its own state nor answers a
// message get.
//
//nolint:paralleltest // it installs the server's forced-order hook (Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the elected leader's apply at it (Hooks.Hold at StreamApply).
func TestForcedOrderAnAgreedStreamLeaderIsAwaitedUntilItServes(t *testing.T) {
	if why, ok := servesOnceElected[natsserver.VERSION]; ok {
		t.Skipf("nats-server %s: %s", natsserver.VERSION, why)
	}
	const (
		account = natsserver.DEFAULT_GLOBAL_ACCOUNT
		stream  = "READINESS"
		held    = "readiness.held"
	)
	hooks := Hook(t)
	c := StartCluster(t, 3)
	setup := Connect(t, c.URL())
	js, err := jetstream.New(setup)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx := Context(t)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{"readiness.>"}, Storage: jetstream.FileStorage, Replicas: 2}); err != nil {
		t.Fatalf("create stream %s: %v", stream, err)
	}
	for range 2 {
		if _, err := js.Publish(ctx, "readiness.before", nil); err != nil {
			t.Fatalf("write readiness.before to stream %s: %v", stream, err)
		}
	}
	setup.Close()

	first := until(t, boundOf(t), fmt.Sprintf("a leader of stream %s that the members agree on and that leads it in its own state", stream), func() (streamLead, bool) {
		lead := c.agreedLead(stream)
		if lead.err == nil && !c.Servers[lead.member].natsServer().JetStreamIsStreamLeader(account, stream) {
			lead.err = fmt.Errorf("the members name %s, which does not lead stream %s in its own state", c.Name(lead.member), stream)
		}
		return lead, lead.err == nil
	})
	leader := first.member
	detail, _, err := ownStream(c.Servers[leader].natsServer(), account, stream)
	if err != nil || detail.Cluster == nil {
		t.Fatalf("read %s's copy of stream %s: %v (%+v)", c.Name(leader), stream, err, detail)
	}
	group := detail.Cluster.RaftGroup
	peer := -1
	for i, server := range c.Servers {
		if _, hosted, err := ownStream(server.natsServer(), account, stream); err == nil && hosted && i != leader {
			peer = i
		}
	}
	if peer < 0 {
		t.Fatalf("no member other than %s holds stream %s", c.Name(leader), stream)
	}

	writer := Connect(t, c.Servers[leader].URL())
	c.Servers[peer].Stop(t)
	if err := writer.Publish(held, nil); err != nil {
		t.Fatalf("write %s to %s: %v", held, c.Name(leader), err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatalf("flush the write of %s to %s: %v", held, c.Name(leader), err)
	}
	until(t, boundOf(t), fmt.Sprintf("%s to append the write of %s to Raft group %s uncommitted, with its peer %s stopped", c.Name(leader), held, group, c.Name(peer)), func() (string, bool) {
		g := c.raftGroup(leader, group)
		if g == nil {
			return "no Raft group " + group, false
		}
		return fmt.Sprintf("state %s, pindex %d, committed %d", g.State, g.PIndex, g.Committed), g.PIndex > g.Committed
	})
	writer.Close()
	c.Servers[leader].Stop(t)

	apply := hooks.Hold(StreamApply, OnServer(c.Servers[leader]), Stream(stream), Subject(held))
	c.Servers[leader].Start(t)
	c.Servers[peer].Start(t)
	t.Logf("held %s", apply.Reached(t))
	awaitAgreed := func() streamLead {
		t.Helper()
		return until(t, boundOf(t), fmt.Sprintf("the members holding stream %s to agree that %s leads it with every copy current", stream, c.Name(leader)), func() (streamLead, bool) {
			lead := c.agreedLead(stream)
			if lead.err == nil && lead.member != leader {
				lead.err = fmt.Errorf("the members agree on %s", c.Name(lead.member))
			}
			return lead, lead.err == nil
		})
	}
	agreed := awaitAgreed()
	if c.Servers[leader].natsServer().JetStreamIsStreamLeader(account, stream) {
		t.Fatalf("%s leads stream %s in its own state while its apply of %s is held: the state this test forces did not arise", c.Name(leader), stream, held)
	}
	want := agreed.lastSeq + 1
	c.AwaitStreamStored(t, account, stream, 1, want)
	t.Logf("every member holding stream %s names %s leader with every copy current; %s stores through sequence %d and has not applied %s, which %s stores at %d",
		stream, c.Name(leader), c.Name(leader), agreed.lastSeq, held, c.Name(peer), want)
	c.AwaitReady(t)
	if ready := awaitAgreed(); ready.lastSeq != agreed.lastSeq {
		t.Fatalf("%s stores through sequence %d once the cluster is ready, and stored through %d when the members first agreed on it", c.Name(leader), ready.lastSeq, agreed.lastSeq)
	}

	returned := make(chan helperReturn, 2)
	var helpers sync.WaitGroup
	helpers.Go(func() {
		returned <- helperReturn{helper: "AwaitAgreedStreamLeader", seq: c.AwaitAgreedStreamLeader(t, stream)}
	})
	helpers.Go(func() {
		c.MoveAgreedStreamLeader(t, stream, leader)
		returned <- helperReturn{helper: "MoveAgreedStreamLeader to " + c.Name(leader)}
	})
	t.Cleanup(func() {
		apply.Release()
		helpers.Wait()
	})
	testwait.Quiet(t, fmt.Sprintf("AwaitAgreedStreamLeader and MoveAgreedStreamLeader, while the agreed leader %s of stream %s holds its apply of %s and does not serve it", c.Name(leader), stream, held),
		returned, unservedSpan,
		"the leader serves only once this test releases its held apply, so no event before the release can end the wait the helpers must keep")
	if lead := c.agreedLead(stream); lead.err != nil || lead.member != leader || lead.lastSeq != agreed.lastSeq {
		t.Fatalf("the members' agreement on %s at sequence %d did not last the %s span: %s", c.Name(leader), agreed.lastSeq, unservedSpan, lead)
	}
	if c.Servers[leader].natsServer().JetStreamIsStreamLeader(account, stream) {
		t.Fatalf("%s came to lead stream %s in its own state within the %s span with its apply of %s held", c.Name(leader), stream, unservedSpan, held)
	}

	apply.Release()
	answers := map[string]uint64{}
	for range 2 {
		answer := receive(t, boundOf(t), "AwaitAgreedStreamLeader and MoveAgreedStreamLeader to return once the leader applied the held write", returned)
		answers[answer.helper] = answer.seq
	}
	if got := answers["AwaitAgreedStreamLeader"]; got != want {
		t.Errorf("AwaitAgreedStreamLeader answered sequence %d once %s applied %s, want %d", got, c.Name(leader), held, want)
	}
}
