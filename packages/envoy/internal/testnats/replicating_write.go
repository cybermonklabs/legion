//go:build unix

package testnats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

var wrongLastSequenceReplicated = &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequenceConstant}

// MoveStreamLeader moves the leader of the global account's stream to member i, and waits
// until the running members agree that member i leads it with every copy current and member i
// serves it (AwaitAgreedStreamLeader), so it needs a replicated stream with every member running.
// It reads each member's own state rather than STREAM.INFO, which draws no answer while the stream
// elects a leader. A step-down request reaches whichever member leads when it lands, so it is sent
// only to a leader the members agree on, and again only once another member leads or two seconds
// passed with no change.
func (c *Cluster) MoveStreamLeader(t testing.TB, stream string, i int) {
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

// AwaitLeaderInterest waits until member i holds the subscription of the global account's stream's
// leader to each subject of that stream, so a message that enters member i reaches the leader.
// MoveStreamLeader does not wait for this: a new leader subscribes only after it leads, and the
// other members hear of it over their routes. AwaitInterest does not tell either, since the
// subscription it finds can be the former leader's.
func (c *Cluster) AwaitLeaderInterest(t testing.TB, stream string, i int) {
	t.Helper()
	untilErr(t, boundOf(t), fmt.Sprintf("member %s to hold the leader's subscription to each subject of stream %s", c.Name(i), stream), func() (error, bool) {
		err := c.leaderInterest(stream, i)
		return err, err == nil
	})
}

func (c *Cluster) leaderInterest(stream string, i int) error {
	lead := c.agreedLead(stream)
	if lead.err != nil {
		return lead.err
	}
	const account = natsserver.DEFAULT_GLOBAL_ACCOUNT
	leader, srv := c.Name(lead.member), c.Servers[i].natsServer()
	detail, held, err := ownStream(c.Servers[lead.member].natsServer(), account, stream)
	if err != nil {
		return fmt.Errorf("the leader %s unread: %w", leader, err)
	}
	if !held {
		return fmt.Errorf("the leader %s holds no stream %s", leader, stream)
	}
	holds := func(subject string) (bool, error) {
		if lead.member == i {
			return ownSubscription(srv, account, subject)
		}
		peers, err := routedFrom(srv, account, subject)
		return peers[leader], err
	}
	for _, subject := range detail.Config.Subjects {
		held, err := holds(subject)
		if err != nil {
			return fmt.Errorf("the subscriptions of %s unread: %w", c.Name(i), err)
		}
		if !held {
			return fmt.Errorf("%s lacks the subscription of the leader %s to %s", c.Name(i), leader, subject)
		}
	}
	return nil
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
	for _, name := range heldRecordHeaders {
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
				change := c.leaderChange(group, term)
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
				t.Errorf("%s", moved(fmt.Sprintf("%s, and the held write drew no answer within %s of it: it may be lost", c.leaderChange(group, term), readWait)))
				return
			}
			if c.leaderChange(group, term) != "" {
				c.settledPast(t, group, leader, term)
			}
			if !leads() {
				answer := "acknowledged"
				if refused != nil {
					answer = fmt.Sprintf("refused: %v", refused)
				}
				t.Errorf("%s", moved(fmt.Sprintf("%s, and member %s no longer leads it, so a later write of the test through its member needs a route (the held write was %s)", c.leaderChange(group, term), info.Cluster.Leader, answer)))
				return
			}
			if refused != nil {
				t.Errorf("the held write of %s in %s did not land: %v", subject, stream, refused)
				return
			}
			if change := c.leaderChange(group, term); change != "" {
				t.Logf("testnats: the held write of %s landed and %s leads stream %s again, after a change of its lead while the routes were frozen: %s", subject, info.Cluster.Leader, stream, change)
			}
			c.awaitApplied(t, stream, group, leader)
		})
	}
	t.Cleanup(release)

	untilErr(t, boundOf(t), fmt.Sprintf("the leader of %s to hold the write of %s in process (a probe answered 10164)", stream, subject), func() (error, bool) {
		if !leads() {
			t.Fatalf("%s", moved(fmt.Sprintf("member %s stopped leading it before it held the write in process (%s)", info.Cluster.Leader, c.leaderChange(group, term))))
		}
		_, err := js.Publish(subject, last.Data, natsgo.ExpectLastSequencePerSubject(last.Sequence+1), natsgo.AckWait(readWait))
		return err, errors.Is(err, wrongLastSequenceReplicated)
	})
	return release
}

var heldRecordHeaders = []string{"KV-Operation", natsgo.MsgRollup}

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

func (c *Cluster) leaderChange(group string, term uint64) string {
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

type RacedKeyValue struct {
	natsgo.KeyValue
	cluster *Cluster
	t       testing.TB

	mu     sync.Mutex
	losses int
	lost   int
}

func (c *Cluster) RaceKeyValue(t testing.TB, kv natsgo.KeyValue, losses int) *RacedKeyValue {
	raced := &RacedKeyValue{KeyValue: kv, cluster: c, t: t, losses: losses}
	t.Cleanup(func() {
		raced.mu.Lock()
		raced.losses = 0
		raced.mu.Unlock()
	})
	return raced
}

func (kv *RacedKeyValue) Lost() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.lost
}

func (kv *RacedKeyValue) race(key string, write func() error) error {
	kv.mu.Lock()
	racing := kv.losses > 0
	if racing {
		kv.losses--
	}
	kv.mu.Unlock()
	if !racing {
		return write()
	}
	kv.t.Helper()
	bucket := kv.Bucket()
	release := kv.cluster.HoldReplicatingWrite(kv.t, "KV_"+bucket, "$KV."+bucket+"."+key)
	err := write()
	release()
	if !replicatedWrongLastSequence(err) {
		kv.t.Errorf("the write of %s raced against a write still being replicated was answered %v, want the replicated stream's wrong last sequence, 10164", key, err)
	}
	kv.mu.Lock()
	kv.lost++
	kv.mu.Unlock()
	return err
}

func (kv *RacedKeyValue) Create(key string, value []byte) (uint64, error) {
	var revision uint64
	err := kv.race(key, func() (err error) { revision, err = kv.KeyValue.Create(key, value); return err })
	return revision, err
}

func (kv *RacedKeyValue) Update(key string, value []byte, last uint64) (uint64, error) {
	var revision uint64
	err := kv.race(key, func() (err error) { revision, err = kv.KeyValue.Update(key, value, last); return err })
	return revision, err
}

func (kv *RacedKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	return kv.race(key, func() error { return kv.KeyValue.Delete(key, opts...) })
}

func (kv *RacedKeyValue) Purge(key string, opts ...natsgo.DeleteOpt) error {
	return kv.race(key, func() error { return kv.KeyValue.Purge(key, opts...) })
}

func replicatedWrongLastSequence(err error) bool {
	var api *jetstream.APIError
	return errors.Is(err, wrongLastSequenceReplicated) ||
		errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

func (kv *RacedKeyValue) Watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racedJetStream{KeyValue: inner, raced: kv}
}

type racedJetStream struct {
	jetstream.KeyValue
	raced *RacedKeyValue
}

func (j *racedJetStream) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	var revision uint64
	err := j.raced.race(key, func() (err error) { revision, err = j.KeyValue.Create(ctx, key, value, opts...); return err })
	return revision, err
}

func (j *racedJetStream) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	var revision uint64
	err := j.raced.race(key, func() (err error) { revision, err = j.KeyValue.Update(ctx, key, value, last); return err })
	return revision, err
}

func (j *racedJetStream) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	return j.raced.race(key, func() error { return j.KeyValue.Delete(ctx, key, opts...) })
}

func (j *racedJetStream) Purge(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	return j.raced.race(key, func() error { return j.KeyValue.Purge(ctx, key, opts...) })
}
