//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

var routeFrozenWrongLastSequence = &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequenceConstant}

func (c *Cluster) HoldReplicatingWrite(t testing.TB, stream, subject string) func() {
	t.Helper()
	info := AwaitSettledStream(t, c.JetStream(t), stream)
	if info.Config.Replicas < 2 {
		t.Fatalf("stream %s has %d copy, want more than one: only a replicated stream holds a write in process", stream, info.Config.Replicas)
	}
	leader := c.Member(info.Cluster.Leader)
	if leader < 0 {
		t.Fatalf("stream %s is led by %q, which is no member of the cluster", stream, info.Cluster.Leader)
	}
	conn := Connect(t, c.Servers[leader].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on %s: %v", info.Cluster.Leader, err)
	}
	last, err := js.GetLastMsg(stream, subject)
	if err != nil {
		t.Fatalf("read the last message of %s in %s: %v", subject, stream, err)
	}
	group := info.Cluster.RaftGroup
	led := c.raftGroup(leader, group)
	if led == nil || led.State != natsserver.Leader.String() {
		t.Fatalf("member %s, which stream %s named its leader, no longer leads its Raft group %s as the hold begins: %+v", info.Cluster.Leader, stream, group, led)
	}
	term := led.Term
	leads := func() bool {
		g := c.raftGroup(leader, group)
		return g != nil && g.State == natsserver.Leader.String()
	}
	moved := func(what string) string {
		return fmt.Sprintf("the lead of stream %s changed while the hold of %s froze the cluster's routes, past term %d, at which %s led it as the hold began: %s", stream, subject, term, info.Cluster.Leader, what)
	}
	thaws := make([]func(), 0, len(c.routes))
	for _, route := range c.routes {
		thaws = append(thaws, route.freeze())
	}
	thaw := func() {
		for _, thaw := range thaws {
			thaw()
		}
	}
	held := natsgo.NewMsg(subject)
	held.Data = last.Data
	for _, name := range routeFrozenRecordHeaders {
		if values := last.Header.Values(name); len(values) > 0 {
			held.Header[name] = values
		}
	}
	held.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(last.Sequence, 10))
	ack, err := js.PublishMsgAsync(held)
	if err != nil {
		thaw()
		t.Fatalf("send the held write of %s: %v", subject, err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			thaw()
			var refused error
			var changedAt time.Time
			lost := false
			until(t, boundOf(t), fmt.Sprintf("the held write of %s in %s to be answered once released", subject, stream), func() (string, bool) {
				select {
				case <-ack.Ok():
					return "acknowledged", true
				case refused = <-ack.Err():
					return fmt.Sprintf("refused: %v", refused), true
				default:
				}
				change := c.routeFrozenLeaderChange(group, term)
				if change == "" {
					return "no answer yet", false
				}
				if changedAt.IsZero() {
					changedAt = time.Now()
				}
				lost = time.Since(changedAt) > readWait
				return "no answer yet, and the lead changed: " + change, lost
			})
			if lost {
				t.Errorf("%s", moved(fmt.Sprintf("%s, and the held write drew no answer within %s of it: it may be lost", c.routeFrozenLeaderChange(group, term), readWait)))
				return
			}
			if c.routeFrozenLeaderChange(group, term) != "" {
				c.settledPast(t, group, leader, term)
			}
			if !leads() {
				answer := "acknowledged"
				if refused != nil {
					answer = fmt.Sprintf("refused: %v", refused)
				}
				t.Errorf("%s", moved(fmt.Sprintf("%s, and member %s no longer leads it, so a later write of the test through its member needs a route (the held write was %s)", c.routeFrozenLeaderChange(group, term), info.Cluster.Leader, answer)))
				return
			}
			if refused != nil {
				t.Errorf("the held write of %s in %s did not land: %v", subject, stream, refused)
				return
			}
			if change := c.routeFrozenLeaderChange(group, term); change != "" {
				t.Logf("testnats: the held write of %s landed and %s leads stream %s again, after a change of its lead while the routes were frozen: %s", subject, info.Cluster.Leader, stream, change)
			}
			c.awaitApplied(t, stream, group, leader)
		})
	}
	t.Cleanup(release)

	untilErr(t, boundOf(t), fmt.Sprintf("the leader of %s to hold the write of %s in process (a probe answered 10164)", stream, subject), func() (error, bool) {
		if !leads() {
			t.Fatalf("%s", moved(fmt.Sprintf("member %s stopped leading it before it held the write in process (%s)", info.Cluster.Leader, c.routeFrozenLeaderChange(group, term))))
		}
		_, err := js.Publish(subject, last.Data, natsgo.ExpectLastSequencePerSubject(last.Sequence+1), natsgo.AckWait(readWait))
		return err, errors.Is(err, routeFrozenWrongLastSequence)
	})
	return release
}

var routeFrozenRecordHeaders = []string{"KV-Operation", natsgo.MsgRollup}

func (c *Cluster) routeFrozenLeaderChange(group string, term uint64) string {
	for i := range c.Servers {
		if g := c.raftGroup(i, group); g != nil && g.Term > term {
			return fmt.Sprintf("member %s lists it at term %d, led by %q", c.Name(i), g.Term, g.Leader)
		}
	}
	return ""
}

func (c *Cluster) settledPast(t testing.TB, group string, i int, term uint64) {
	t.Helper()
	end := time.Now().Add(readWait)
	until(t, boundOf(t), fmt.Sprintf("member %s to settle the lead of Raft group %s past term %d", c.Name(i), group, term), func() (string, bool) {
		g := c.raftGroup(i, group)
		return fmt.Sprintf("%+v", g), g != nil && g.Term > term && g.Leader != "" || !time.Now().Before(end)
	})
}
