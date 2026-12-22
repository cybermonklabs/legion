//go:build odatrace && unix

package testnats

import (
	"context"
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

// wrongLastSequenceReplicated is JetStream's wrong last sequence as the leader of a stream of more
// than one copy answers it for a write that came while another write of the same subject was still
// being replicated: error 10164, where a write over a revision already replaced is answered 10071.
var wrongLastSequenceReplicated = &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequenceConstant}

// HoldStores holds every running member's store of the next write of subject in stream, a stream
// of more than one copy on the cluster, at the hooked server's StreamApply, through hooks, the
// test's hook (Hook), and returns the func that lets each copy store it, which runs once however
// often it is called and once more when the test ends. Until then the write is in process at the
// stream's leader: the leader answers a write of subject that names the subject's last sequence
// 10164, and refuses a publish under the held write's message id as still in process (10158,
// nats-server's JSStreamDuplicateMessageConflict), since it takes the subject and the id out of
// process only once its own copy has stored the write (applyStreamMsgOp,
// server/jetstream_cluster.go:6269-6335, and processJetStreamMsgWithBatch,
// server/stream.go:7540-7555, in nats-server v2.15.4). The routes carry the stream's Raft
// heartbeats and acknowledgements as ever, so neither a follower's election timeout nor the
// leader's check of its quorum ends the hold, however long a test keeps it. A hold no write
// reached by the test's end fails the test (Hook).
func (c *Cluster) HoldStores(t testing.TB, hooks *Hooks, stream, subject string) func() {
	t.Helper()
	holds := c.holdStores(hooks, stream, subject)
	release := sync.OnceFunc(func() {
		for _, hold := range holds {
			hold.Release()
		}
	})
	t.Cleanup(release)
	return release
}

// holdStores arms HoldStores's holds, one for each running member.
func (c *Cluster) holdStores(hooks *Hooks, stream, subject string) []*Hold {
	var holds []*Hold
	for _, server := range c.Servers {
		if server.natsServer() != nil {
			holds = append(holds, hooks.Hold(StreamApply, OnServer(server), Stream(stream), Subject(subject)))
		}
	}
	return holds
}

// HoldReplicatingWrite puts a write of subject in stream, a stream of more than one copy on the
// cluster, where every running copy holds it in its log and none has stored it, and returns the
// func that lets it land and returns once every copy has applied it (awaitApplied), which runs once
// however often it is called and once more when the test ends. While the write is held, the leader
// answers every other write of subject that names the subject's last sequence (a Create, an
// Update, a Delete or Purge with nats.LastRevision, a publish with
// nats.ExpectLastSequencePerSubject) with JetStream's wrong last sequence as error 10164
// (nats-server's checkMsgHeadersPreClusteredProposal, its expectedPerSubjectInProcess), the answer
// such a write meets on a replicated bucket when it loses a race to a write still being replicated:
// on a stream of one copy every such loser is answered 10071.
//
// The held write is the subject's last message written again over that message's sequence, so the
// record it leaves is the one that was there, at a new revision, as a writer that rewrote the same
// record leaves it: the same data and the headers that make the record what it is
// (heldRecordHeaders), so a delete marker is rewritten as a delete marker and a purge as a purge.
// The subject must hold a message. Every running member's store of the write is held, as
// HoldStores holds it, through hooks, the test's hook (Hook), so a read any copy answers finds the
// record the write rewrites, and nothing else is held. The hold returns only once every running
// member holds its store of the write and the leader answers a write of subject with 10164, so the
// next write meets the held one.
//
// A change of the stream's lead while the write is held, such as a stop of the leader's member
// makes, fails the release by name: when the held write draws no answer within readWait of the
// change (leaderChange), and when, once it is answered, member leader no longer leads the stream;
// a change after which the held write landed and the same member leads again is only logged. The
// probe fails by name when member leader's own copy stops leading, the one change that keeps the
// probe from being answered.
func (c *Cluster) HoldReplicatingWrite(t testing.TB, hooks *Hooks, stream, subject string) func() {
	t.Helper()
	return c.holdReplicatingWrite(t, hooks, stream, subject).release
}

// replicatingHold is a hold HoldReplicatingWrite made: its release, and what a probe of it needs,
// the connection to the leader's member made as the hold began and the subject's last message,
// which the held write rewrites.
type replicatingHold struct {
	release func()
	conn    *natsgo.Conn
	js      natsgo.JetStreamContext
	subject string
	last    *natsgo.RawStreamMsg
}

// holdReplicatingWrite is HoldReplicatingWrite, returning the hold.
func (c *Cluster) holdReplicatingWrite(t testing.TB, hooks *Hooks, stream, subject string) *replicatingHold {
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
	// The term member leader leads the stream's Raft group at as the hold begins: a copy at a later
	// term is one that campaigned while the write was held (leaderChange).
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
		return fmt.Sprintf("the lead of stream %s changed while the write of %s was held, past term %d, at which %s led it as the hold began: %s", stream, subject, term, info.Cluster.Leader, what)
	}
	holds := c.holdStores(hooks, stream, subject)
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
		t.Fatalf("send the held write of %s: %v", subject, err)
	}
	// release runs its body once through a sync.Once's Do, not sync.OnceFunc: a wait below that
	// reaches its end (until, testDeadline) fails t through t.Fatalf, which ends the goroutine with
	// runtime.Goexit. Once.Do lets that Goexit through, so the row fails by name, where OnceFunc's
	// recover reads nil and calls panic(nil) (sync/oncefunc.go:23-31), which ends the whole test
	// binary.
	var once sync.Once
	release := func() {
		once.Do(func() {
			for _, hold := range holds {
				hold.Release()
			}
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
				// The answer can come before member leader has heard of the later term (its copy
				// committed the write at the old one): it learns of it from the campaign's vote
				// request, and then steps down and campaigns. So who leads is judged once member
				// leader's own copy is past term and names a leader, or once readWait has passed.
				c.settledPast(t, group, leader, term)
			}
			if !leads() {
				answer := "acknowledged"
				if refused != nil {
					answer = fmt.Sprintf("refused: %v", refused)
				}
				t.Errorf("%s", moved(fmt.Sprintf("%s, and member %s no longer leads it (the held write was %s)", c.leaderChange(group, term), info.Cluster.Leader, answer)))
				return
			}
			if refused != nil {
				t.Errorf("the held write of %s in %s did not land: %v", subject, stream, refused)
				return
			}
			if change := c.leaderChange(group, term); change != "" {
				t.Logf("testnats: the held write of %s landed and %s leads stream %s again, after a change of its lead while the write was held: %s", subject, info.Cluster.Leader, stream, change)
			}
			c.awaitApplied(t, stream, group, leader)
		})
	}
	t.Cleanup(release)
	for _, hold := range holds {
		hold.Reached(t)
	}

	// Each probe waits readWait for its answer, so one that draws none is sent again, until the end
	// of a wait on a server's own fact (until, testDeadline). A hold whose wait reaches that end is
	// released by the cleanup registered above.
	hold := &replicatingHold{release: release, conn: conn, js: js, subject: subject, last: last}
	until(t, boundOf(t), fmt.Sprintf("the leader of %s to hold the write of %s in process (a probe answered 10164)", stream, subject), func() (error, bool) {
		if !leads() {
			t.Fatalf("%s", moved(fmt.Sprintf("member %s stopped leading it before it held the write in process (%s)", info.Cluster.Leader, c.leaderChange(group, term))))
		}
		err := hold.probe()
		return err, errors.Is(err, wrongLastSequenceReplicated)
	})
	return hold
}

// probe sends a write of the hold's subject that names a sequence the subject does not hold, so the
// leader never proposes it: it is answered 10071 until the held write is in process, and 10164 from
// then on until the release. It waits readWait for the answer.
func (h *replicatingHold) probe() error {
	_, err := h.js.Publish(h.subject, h.last.Data, natsgo.ExpectLastSequencePerSubject(h.last.Sequence+1), natsgo.AckWait(readWait))
	return err
}

// HeldRace is a hold of a write in process (HoldReplicatingWrite) whose release waits for the
// stream's leader to answer the writes that race it (Lose), not for those answers to reach their
// client.
type HeldRace struct {
	hold *replicatingHold
	// sent receives each write of the subject that reaches the leader's member once the hold stands.
	sent *natsgo.Subscription
}

// HoldRace holds a write of subject in stream in process, as HoldReplicatingWrite does, and from
// then on watches the leader's member for the writes of subject that race it (Lose).
func (c *Cluster) HoldRace(t testing.TB, hooks *Hooks, stream, subject string) *HeldRace {
	t.Helper()
	hold := c.holdReplicatingWrite(t, hooks, stream, subject)
	sent, err := hold.conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("watch the leader of %s for the writes of %s: %v", stream, subject, err)
	}
	if err := hold.conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the watch of %s's leader for the writes of %s: %v", stream, subject, err)
	}
	return &HeldRace{hold: hold, sent: sent}
}

// Lose runs write on a goroutine of its own and returns its answer. write sends writes writes of the
// subject, each to the stream's leader, that lose to the held write. Lose lets the held write land
// once the leader has answered the last of them, not once write has returned, so an answer that
// reaches its client late holds the write no longer.
//
// Once the watch has received a write, the leader's member has handed it to the stream's own
// subscription too, and the stream answers what it is handed in order (stream.go:6590 and
// :8754-8767 in nats-server v2.15.4). So a probe sent once the watch has received the last of the
// writes is answered only once those writes have been.
func (r *HeldRace) Lose(t testing.TB, writes int, write func() error) error {
	t.Helper()
	answered := make(chan error, 1)
	go func() { answered <- write() }()
	end := boundOf(t)
	ctx := Context(t)
	subject := r.hold.subject
	for range writes {
		if _, err := r.sent.NextMsgWithContext(ctx); err != nil {
			t.Fatalf("wait for a raced write of %s to reach the stream's leader: %v", subject, err)
		}
	}
	until(t, end, fmt.Sprintf("the leader to answer a probe of %s sent after the raced writes", subject), func() (error, bool) {
		err := r.hold.probe()
		if err == nil {
			t.Fatalf("the leader stored a probe of %s: the held write was no longer in process", subject)
		}
		var refused *natsgo.APIError
		return err, errors.As(err, &refused)
	})
	r.hold.release()
	_ = r.sent.Unsubscribe()
	return receive(t, end, fmt.Sprintf("the answer of the raced write of %s", subject), answered)
}

// heldRecordHeaders are the headers of a stored KV record that make it the record it is, which
// HoldReplicatingWrite copies onto its rewrite. nats.go v1.55.0's KV stores none on a Put, and
// Nats-Expected-Last-Subject-Sequence alone on a Create or an Update; a Delete stores
// KV-Operation: DEL, and a Purge KV-Operation: PURGE and Nats-Rollup: sub (kv.go:842-847), with
// Nats-Expected-Last-Subject-Sequence beside either when it names a revision. KV-Operation makes a
// record a marker, which a read answers as no key, and Nats-Rollup makes a purge drop the subject's
// earlier records, as the purge it rewrites did. Nats-Expected-Last-Subject-Sequence is no part of
// the record but the condition its writer sent it under; the rewrite carries its own.
var heldRecordHeaders = []string{"KV-Operation", natsgo.MsgRollup}

// leaderChange says how the lead of the Raft group named group has changed since a leader led it
// at term: "member <name> lists it at term <n>, led by <leader>" for the first running member
// whose copy is at a later term, a candidate's included, or "" while none is.
func (c *Cluster) leaderChange(group string, term uint64) string {
	for i := range c.Servers {
		if g := c.raftGroup(i, group); g != nil && g.Term > term {
			return fmt.Sprintf("member %s lists it at term %d, led by %q", c.Name(i), g.Term, g.Leader)
		}
	}
	return ""
}

// settledPast waits, for readWait at most, until member i's copy of the Raft group named group is
// past term and names a leader: once a copy has campaigned past term, member i settles on the
// group's new term after an election, and who leads the group is then known to member i.
func (c *Cluster) settledPast(t testing.TB, group string, i int, term uint64) {
	t.Helper()
	end := time.Now().Add(readWait)
	until(t, boundOf(t), fmt.Sprintf("member %s to settle the lead of Raft group %s past term %d", c.Name(i), group, term), func() (string, bool) {
		g := c.raftGroup(i, group)
		return fmt.Sprintf("%+v", g), g != nil && g.Term > term && g.Leader != "" || !time.Now().Before(end)
	})
}

// RacedKeyValue is a handle of a bucket of more than one copy on a cluster whose next conditional
// writes each lose a race to a write of the same key still being replicated (Cluster.RaceKeyValue).
type RacedKeyValue struct {
	natsgo.KeyValue
	cluster *Cluster
	hooks   *Hooks
	t       testing.TB

	mu     sync.Mutex
	losses int
	lost   int
}

// RaceKeyValue wraps kv, a handle of a bucket of more than one copy on the cluster, so that each of
// its next losses writes that name a revision - a Create, an Update, and a Delete or Purge with
// nats.LastRevision - is sent while HoldRace holds a rewrite of the key's record in process at the
// bucket's leader, and that rewrite lands once the leader has answered the write (HeldRace.Lose):
// the write loses to a writer whose write was still being replicated, and the leader answers it
// 10164, as a replicated bucket answers the loser of such a race. A raced write answered anything
// else fails the test, so a race that did not happen is never read as one that was answered as
// wanted, and Lost counts the writes that lost. Every later write, and every other call, reaches the
// bucket as it is, and so does every write once t has ended: a race a failed test left armed does
// not reach into the next test that writes through the same handle.
//
// A Create of a key whose record is a delete or purge marker sends two writes: nats.go sends it at
// revision 0, reads the key back on that write's refusal, and sends it again at the marker's
// revision (kv.go:739-749, and jetstream/kv.go:1106-1112, in the nats.go the module links). The
// hold then stands until the leader has answered the second, so the write stays held while the
// first answer reaches the client.
//
// What HoldReplicatingWrite requires holds for each raced write: the key holds a record (a Create
// of a key that has none cannot lose this way), and the write names a revision (an unconditional
// one is stored behind the held write, and its answer waits for the release). A hold that fails
// calls t.Fatalf, which ends the test from the test's goroutine and panics the test binary from any
// other (a caller's bus.BoundedOn).
func (c *Cluster) RaceKeyValue(t testing.TB, hooks *Hooks, kv natsgo.KeyValue, losses int) *RacedKeyValue {
	raced := &RacedKeyValue{KeyValue: kv, cluster: c, hooks: hooks, t: t, losses: losses}
	t.Cleanup(func() {
		raced.mu.Lock()
		raced.losses = 0
		raced.mu.Unlock()
	})
	return raced
}

// Lost is how many writes have lost a race so far.
func (kv *RacedKeyValue) Lost() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.lost
}

// race sends write, which writes key, losing it a race while races are left. create says write is a
// Create, which sends a second write over a marker.
func (kv *RacedKeyValue) race(key string, create bool, write func() error) error {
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
	held := kv.cluster.HoldRace(kv.t, kv.hooks, "KV_"+bucket, "$KV."+bucket+"."+key)
	writes := 1
	if operation := held.hold.last.Header.Get("KV-Operation"); create && (operation == "DEL" || operation == "PURGE") {
		writes = 2
	}
	err := held.Lose(kv.t, writes, write)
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
	err := kv.race(key, true, func() (err error) { revision, err = kv.KeyValue.Create(key, value); return err })
	return revision, err
}

func (kv *RacedKeyValue) Update(key string, value []byte, last uint64) (uint64, error) {
	var revision uint64
	err := kv.race(key, false, func() (err error) { revision, err = kv.KeyValue.Update(key, value, last); return err })
	return revision, err
}

func (kv *RacedKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	return kv.race(key, false, func() error { return kv.KeyValue.Delete(key, opts...) })
}

func (kv *RacedKeyValue) Purge(key string, opts ...natsgo.DeleteOpt) error {
	return kv.race(key, false, func() error { return kv.KeyValue.Purge(key, opts...) })
}

// replicatedWrongLastSequence reports whether err is the replicated stream's wrong last sequence,
// 10164, as the legacy handle answers it (nats.APIError) or as the jetstream handle does
// (jetstream.APIError).
func replicatedWrongLastSequence(err error) bool {
	var api *jetstream.APIError
	return errors.Is(err, wrongLastSequenceReplicated) ||
		errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

// Watching wraps inner, the bucket's jetstream handle, so that its conditional writes race as the
// legacy handle's do and count with them: a write given its caller's context
// (bus.KeyValue.CreateWithin, UpdateWithin, DeleteWithin) goes through the jetstream handle, so a
// test installs both (bus.NewKeyValue(raced, raced.Watching(inner), streams)).
func (kv *RacedKeyValue) Watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racedJetStream{KeyValue: inner, raced: kv}
}

// racedJetStream is RacedKeyValue's jetstream twin.
type racedJetStream struct {
	jetstream.KeyValue
	raced *RacedKeyValue
}

func (j *racedJetStream) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	var revision uint64
	err := j.raced.race(key, true, func() (err error) { revision, err = j.KeyValue.Create(ctx, key, value, opts...); return err })
	return revision, err
}

func (j *racedJetStream) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	var revision uint64
	err := j.raced.race(key, false, func() (err error) { revision, err = j.KeyValue.Update(ctx, key, value, last); return err })
	return revision, err
}

func (j *racedJetStream) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	return j.raced.race(key, false, func() error { return j.KeyValue.Delete(ctx, key, opts...) })
}

func (j *racedJetStream) Purge(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	return j.raced.race(key, false, func() error { return j.KeyValue.Purge(ctx, key, opts...) })
}
