//go:build natslive

// The owner's readers of envoy_presence and envoy_session_positions, each through its partition's
// reader durable, against the buckets the rig makes, written as a session's libraries write them, by
// the operator here.

package store_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// sessionOf is a session of partition of partitions, its id beginning with prefix.
func sessionOf(t *testing.T, prefix string, partition, partitions uint32) string {
	t.Helper()
	for i := range 10_000 {
		if sid := fmt.Sprintf("%s_%d", prefix, i); native.FanoutPartition(sid, partitions) == partition {
			return sid
		}
	}
	t.Fatalf("no session %s_<n> of partition %d of %d", prefix, partition, partitions)
	return ""
}

// bucket is the operator's handle on one of the rig's buckets.
func (w *world) bucket(t *testing.T, name string) jetstream.KeyValue {
	t.Helper()
	kv, err := w.ops.JetStream("KV_"+name).KeyValue(testnats.Context(t), name)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	return kv
}

// presenceRecord is the key and value of a presence of sid's client instance in envoy_presence, as
// its library writes them.
func presenceRecord(t *testing.T, sid, instance string) (string, []byte) {
	t.Helper()
	p := native.Presence{SessionID: sid, ClientInstanceID: instance, Plugin: "envoy-test", PluginVersion: "1.0.0", Host: "host-a", Dir: "/work", Title: "a test session"}
	key, err := p.Key()
	if err != nil {
		t.Fatalf("the presence key of %s: %v", sid, err)
	}
	raw, err := native.EncodePresence(p)
	if err != nil {
		t.Fatalf("encode a presence of %s: %v", sid, err)
	}
	return key, raw
}

// putPresence stores a presence of sid's client instance in envoy_presence, as its library does,
// and returns its revision.
func (w *world) putPresence(t *testing.T, sid, instance string) uint64 {
	t.Helper()
	key, raw := presenceRecord(t, sid, instance)
	revision, err := w.bucket(t, native.PresenceBucket).Put(testnats.Context(t), key, raw)
	if err != nil {
		t.Fatalf("store a presence of %s: %v", sid, err)
	}
	return revision
}

// checked is one absence check's answer.
type checked struct {
	writes []protocol.Write
	err    error
}

// nearLimit is a core of partition 0 of partitions in which sid's context has been absent for a
// minute short of protocol.AbsenceLimit, as its former owner left the clock.
func nearLimit(t *testing.T, sid string, partitions uint32) *protocol.Partition {
	t.Helper()
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: partitions, ScopePermits: native.ScopePermits}, protocol.State{
		Contexts: map[protocol.ContextKey]protocol.ContextState{{Session: sid, Context: ctxN(1)}: {
			Status: listenerwire.FanoutContextStatusRegistered, Change: newChangeID(), Cut: 1, Revision: 1, Epoch: 1, Parts: 1,
			Scope: testScope, Absence: protocol.AbsenceLimit - time.Minute,
		}},
	})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	return core
}

// checkTwice runs reader's first two checks of absence on core, two minutes apart on the owner's
// clock, in a goroutine of their own, and answers each on the channel it returns.
func checkTwice(t *testing.T, reader *store.PresenceReader, core *protocol.Partition) <-chan checked {
	checks := make(chan checked, 2)
	now := time.Now()
	go func() {
		for _, at := range []time.Time{now, now.Add(2 * time.Minute)} {
			writes, err := reader.CheckAbsence(testnats.Context(t), core, at)
			checks <- checked{writes, err}
			if err != nil {
				return
			}
		}
	}()
	return checks
}

// requireNoRetirement fails the test unless both checks answer and owe nothing.
func requireNoRetirement(t *testing.T, checks <-chan checked) {
	t.Helper()
	for i := range 2 {
		got := testwait.Receive(t, fmt.Sprintf("absence check %d", i+1), checks)
		if got.err != nil {
			t.Fatalf("absence check %d: %v", i+1, got.err)
		}
		for _, write := range got.writes {
			t.Errorf("absence check %d owes a %s of %s/%s naming revision %d: the clock counted before the session's newest presence was read", i+1, write.Kind, write.Session, write.Context, write.Revision)
		}
	}
}

// A partition's first start resets its presence reader to envoy_presence's first sequence: with
// age removal having raised the stream's first sequence above 1, the reader reads from the first
// stored message, the presence of a session whose context its former owner left a minute short of
// the absence limit, which a first start on a shortened clock must not retire. The owner's first two
// checks of absence, two minutes apart, owe no retirement, and the core holds the presence, of the
// stream's first stored message.
func TestAFirstStartReadsThePresenceBucketFromItsFirstStoredMessage(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_first", 0, partitions)
	w.putPresence(t, sessionOf(t, "ses_filler", 1, partitions), "instance-filler")
	fanouttest.AgeOutPresence(t, w.ops)
	first := w.putPresence(t, sid, "instance-a")
	if first <= 1 {
		t.Fatalf("the presence is stored at %d, want a first sequence above 1", first)
	}
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, scan.ReaderDurable(native.PresenceBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	core := nearLimit(t, sid, partitions)
	requireNoRetirement(t, checkTwice(t, reader, core))
	if _, ok := core.State().Presence[sid]; !ok {
		t.Errorf("the core holds no presence of %s, which the stream's first stored message holds", sid)
	}
	if got := reader.Applied(); got.Seq != first || got.StreamID != w.streamID(t, "KV_"+native.PresenceBucket) {
		t.Errorf("the reader's applied position is %+v, want %d under the bucket's identity", got, first)
	}
}

// presencePulls counts the pulls of partition 0's presence reader durable that proxy has relayed.
func presencePulls(proxy *testnats.Proxy) func() int {
	next := "$JS.API.CONSUMER.MSG.NEXT.KV_" + native.PresenceBucket + "." + scan.ReaderDurable(native.PresenceBucket, 0)
	return func() int {
		n := 0
		for _, pull := range proxy.Traffic().PullRequests {
			if pull.Subject == next {
				n++
			}
		}
		return n
	}
}

// The owner's first check of absence reads envoy_presence's last sequence at the stream's leader
// and waits until a delivery reaches it, whatever the durable's own server reports. A returned
// session's newest presence is stored at the leader after another session's, before the owner's
// activation. The presence durable delivers both while the server's answers to the owner's
// connection are held back, until each pull that took them has given up, so both deliveries are
// lost on their way: the durable's server holds nothing pending while the reader has read neither,
// as a durable whose server lags the leader answers. The owner's first two checks, two minutes
// apart on a clock its former owner left a minute short of the absence limit, wait; a later write
// shows the reader the skipped deliveries, it reads the newest presence again, and neither check
// owes the session's retirement.
func TestTheFirstAbsenceCheckWaitsForTheLeadersLastPresence(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_returned", 0, partitions)
	other := sessionOf(t, "ses_other", 1, partitions)
	w.putPresence(t, other, "instance-b")
	newest := w.putPresence(t, sid, "instance-a")
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	durable := scan.ReaderDurable(native.PresenceBucket, 0)
	next := "$JS.API.CONSUMER.MSG.NEXT.KV_" + native.PresenceBucket + "." + durable
	pulls := presencePulls(proxy)
	// The reader's pulls of one delivery are held back until the server's answers are.
	held := proxy.Withhold(next, `"batch":1`)
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, durable, store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	testwait.Receive(t, "the reader's first pull, held back", held.Held())
	proxy.FreezeServerReplies()
	held.Release()
	testwait.Until(t, "the presence durable to deliver the newest presence", func() (uint64, bool) {
		got := fanouttest.ReaderDelivered(t, w.ops, native.PresenceBucket, 0)
		return got, got >= newest
	})
	delivered := pulls()
	testwait.Until(t, "a pull of the reader after the one that took the newest presence gave up", func() (int, bool) {
		n := pulls()
		return n, n > delivered
	})
	proxy.Restore()

	core := nearLimit(t, sid, partitions)
	before := pulls()
	checks := checkTwice(t, reader, core)
	testwait.Until(t, "two more pulls of the presence reader, or an absence check's answer", func() (int, bool) {
		n := pulls()
		return n, len(checks) > 0 || n >= before+2
	})
	w.putPresence(t, other, "instance-b")
	requireNoRetirement(t, checks)
	if _, ok := core.State().Presence[sid]; !ok {
		t.Errorf("the core holds no presence of %s, whose newest presence the leader held", sid)
	}
}

// Each check of absence reads envoy_presence's last sequence at the stream's leader again, not
// only the owner's first. The owner's first check ends on a core whose session's context its
// former owner left a minute short of the absence limit. Then the session returns: its newest
// presence is stored at the leader while every pull of the presence durable is held back. The
// owner's second check, two minutes later on its clock, waits for that presence; once the pulls go
// on and a later write shows the reader the delivery its held pull lost, it reads the presence, and
// the check owes no retirement.
func TestEachAbsenceCheckWaitsForThePresenceTheLeaderHeldWhenItBegan(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_returned", 0, partitions)
	other := sessionOf(t, "ses_other", 1, partitions)
	w.putPresence(t, other, "instance-b")
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	durable := scan.ReaderDurable(native.PresenceBucket, 0)
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, durable, store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	core := nearLimit(t, sid, partitions)
	now := time.Now()
	writes, err := reader.CheckAbsence(testnats.Context(t), core, now)
	if err != nil {
		t.Fatalf("the first absence check: %v", err)
	}
	if len(writes) > 0 {
		t.Fatalf("the first absence check owes %d writes, want none before the clock has counted", len(writes))
	}

	pulls := presencePulls(proxy)
	held := proxy.Withhold("$JS.API.CONSUMER.MSG.NEXT.KV_"+native.PresenceBucket+"."+durable, "")
	testwait.Receive(t, "a pull of the reader, held back", held.Held())
	w.putPresence(t, sid, "instance-a")
	checks := make(chan checked, 1)
	go func() {
		writes, err := reader.CheckAbsence(testnats.Context(t), core, now.Add(2*time.Minute))
		checks <- checked{writes, err}
	}()
	before := pulls()
	testwait.Until(t, "two more pulls of the presence reader, held back, or the second check's answer", func() (int, bool) {
		n := pulls()
		return n, len(checks) > 0 || n >= before+2
	})
	held.Release()
	// Each pull held back takes a delivery the reader never hears of once released; the reader
	// reads them again once a later delivery shows it the skipped ones.
	testwait.Until(t, "the second absence check, while another session writes its presence", func() (int, bool) {
		if len(checks) > 0 {
			return len(checks), true
		}
		w.putPresence(t, other, "instance-b")
		return 0, false
	})
	got := <-checks
	if got.err != nil {
		t.Fatalf("the second absence check: %v", got.err)
	}
	for _, write := range got.writes {
		t.Errorf("the second absence check owes a %s of %s/%s naming revision %d: it weighed absence before the session's newest presence, which the leader held when the check began", write.Kind, write.Session, write.Context, write.Revision)
	}
	if _, ok := core.State().Presence[sid]; !ok {
		t.Errorf("the core holds no presence of %s, whose newest presence the leader held", sid)
	}
}

// The reader durables take no acknowledgement, so a delivery lost on its way to the reader, as one
// the server sends while the reader's pull expires is, counts as delivered and comes no more. Each
// row below loses the delivery that answers one pull of one delivery, with nothing written to the
// bucket after it, and requires the reader to take that write again within its recovery
// (withinRecovery).

// losePull drops the server's answer to the next pull of one delivery of partition 0's reader
// durable on bucket that crosses proxy, as a network that loses that one reply does, and goes on
// counting the reader's pulls of one delivery (LostAnswers.Requests).
func losePull(proxy *testnats.Proxy, bucket string) *testnats.LostAnswers {
	return proxy.LoseAnswers("$JS.API.CONSUMER.MSG.NEXT.KV_"+bucket+"."+scan.ReaderDurable(bucket, 0), `"batch":1`, 1, 0)
}

// loseWrite stores a write through write once the reader's next pull of one delivery of bucket has
// crossed proxy, within that pull's wait, so the answer dropped is the write's delivery
// (requireLost), and returns the write's sequence and the loss.
func (w *world) loseWrite(t *testing.T, proxy *testnats.Proxy, bucket string, write func() uint64) (uint64, *testnats.LostAnswers) {
	t.Helper()
	lost := losePull(proxy, bucket)
	testwait.Until(t, "the reader's next pull of one delivery", func() (int, bool) {
		n := lost.Requests()
		return n, n > 0
	})
	seq := write()
	w.requireLost(t, lost, bucket, seq)
	return seq, lost
}

// requireLost waits until lost has dropped its answer, and fails the test unless partition 0's
// reader durable on bucket has delivered seq by then: the answer dropped was that delivery, not the
// end of a pull that expired with none.
func (w *world) requireLost(t *testing.T, lost *testnats.LostAnswers, bucket string, seq uint64) {
	t.Helper()
	testwait.Receive(t, "the dropped answer to the reader's pull", lost.Lost())
	if got := fanouttest.ReaderDelivered(t, w.ops, bucket, 0); got < seq {
		t.Fatalf("the reader durable of %s has delivered through %d, below the write at %d: the answer dropped was the end of a pull that expired with no delivery", bucket, got, seq)
	}
}

// recoveryPulls is the most pulls of one delivery a reader sends from a moment it stands below a
// last sequence its bucket's leader answered to the first it sends after it takes that sequence
// again: the pull under way, one that expires with no delivery, the pull after its reset, which
// takes the delivery, and the one it sends at once after the batch that follows.
const recoveryPulls = 4

// withinRecovery waits until done reports true, and fails the test, naming what, where lost counts
// more than recoveryPulls further pulls of the reader first.
func withinRecovery(t *testing.T, what string, lost *testnats.LostAnswers, done func() bool) {
	t.Helper()
	from := lost.Requests()
	var pulls int
	testwait.Until(t, what+", or the reader's pulls past its recovery", func() (int, bool) {
		pulls = lost.Requests() - from
		return pulls, done() || pulls > recoveryPulls
	})
	if !done() {
		t.Fatalf("%s: none after %d more pulls of one delivery, so the reader stays below the last sequence its bucket's leader answered and its durable never sends the lost delivery again", what, pulls)
	}
}

// The owner's first check of absence ends on a core whose session's context its former owner left
// a minute short of the absence limit. Then the session returns: the delivery of its newest
// presence, the answer to the reader's pull of one delivery, is lost on the way, and nothing is
// written to envoy_presence after it. The owner's second check, two minutes later on its clock,
// reads that presence as envoy_presence's last sequence at the leader and waits for it; the reader,
// below that sequence for a whole pull with no delivery, resets its durable past the last presence
// it took and reads the presence again, so the check ends within the reader's recovery and owes no
// retirement.
func TestAnAbsenceCheckEndsPastAPresenceWhoseDeliveryWasLost(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_returned", 0, partitions)
	w.putPresence(t, sessionOf(t, "ses_other", 1, partitions), "instance-b")
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, scan.ReaderDurable(native.PresenceBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	core := nearLimit(t, sid, partitions)
	now := time.Now()
	if writes, err := reader.CheckAbsence(testnats.Context(t), core, now); err != nil || len(writes) > 0 {
		t.Fatalf("the first absence check answers %v, %v; want nothing before the clock has counted", writes, err)
	}

	newest, lost := w.loseWrite(t, proxy, native.PresenceBucket, func() uint64 { return w.putPresence(t, sid, "instance-a") })
	reader.Apply(core)
	if got := reader.Applied(); got.Seq >= newest {
		t.Fatalf("the reader took envoy_presence through %d, past the presence at %d whose delivery was lost", got.Seq, newest)
	}
	checks := make(chan checked, 1)
	go func() {
		writes, err := reader.CheckAbsence(testnats.Context(t), core, now.Add(2*time.Minute))
		checks <- checked{writes, err}
	}()
	withinRecovery(t, "the second absence check's answer", lost, func() bool { return len(checks) > 0 })
	got := <-checks
	if got.err != nil {
		t.Fatalf("the second absence check: %v", got.err)
	}
	for _, write := range got.writes {
		t.Errorf("the second absence check owes a %s of %s/%s naming revision %d: it weighed absence before the session's newest presence, whose delivery was lost", write.Kind, write.Session, write.Context, write.Revision)
	}
	if _, ok := core.State().Presence[sid]; !ok {
		t.Errorf("the core holds no presence of %s, whose newest presence the leader held", sid)
	}
}

// A former owner reads envoy_presence to its tail and crashes, and a returned session then writes
// its newest presence. The successor takes the partition over and resets the presence durable to
// the sequence after the former owner's position, and the delivery of that presence, the answer to
// the successor's first pull, is lost on the way, with nothing written after it. The successor's
// first two checks of absence, two minutes apart on a clock the former owner left a minute short of
// the absence limit, end within the reader's recovery: the reader, below the last sequence the
// first check read at the leader for a whole pull with no delivery, resets its durable and reads
// the presence again, and neither check owes the session's retirement.
func TestATakeoversAbsenceChecksEndPastAPresenceWhoseDeliveryItsFirstPullLost(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_returned", 0, partitions)
	w.putPresence(t, sessionOf(t, "ses_other", 1, partitions), "instance-b")
	durable := scan.ReaderDurable(native.PresenceBucket, 0)
	a, _, aProxy := w.acquire(t, 0, config(0, holderA))
	former, err := a.ReadPresence(testnats.Context(t), partitions, durable, store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the former owner's presence reader: %v", err)
	}
	if _, err := former.CheckAbsence(testnats.Context(t), nearLimit(t, sid, partitions), time.Now()); err != nil {
		t.Fatalf("the former owner's absence check: %v", err)
	}
	recorded := former.Applied()
	aProxy.Cut()
	former.Stop()
	newest := w.putPresence(t, sid, "instance-a")

	b, _, bProxy := w.acquire(t, 1, config(0, holderB))
	lost := losePull(bProxy, native.PresenceBucket)
	successor, err := b.ReadPresence(testnats.Context(t), partitions, durable, recorded)
	if err != nil {
		t.Fatalf("the successor's presence reader from %+v: %v", recorded, err)
	}
	t.Cleanup(successor.Stop)
	w.requireLost(t, lost, native.PresenceBucket, newest)
	core := nearLimit(t, sid, partitions)
	successor.Apply(core)
	if got := successor.Applied(); got.Seq >= newest {
		t.Fatalf("the successor took envoy_presence through %d, past the presence at %d whose delivery was lost", got.Seq, newest)
	}
	checks := checkTwice(t, successor, core)
	withinRecovery(t, "the successor's first absence check's answer", lost, func() bool { return len(checks) > 0 })
	requireNoRetirement(t, checks)
	if _, ok := core.State().Presence[sid]; !ok {
		t.Errorf("the core holds no presence of %s, whose newest presence the leader held", sid)
	}
}

// handledAt is a change of a native position to a handled one of the source at seq of
// ENVOY_NOTIFICATIONS of identity notifications, raising read_seq and mailbox_seq to seq.
func handledAt(notifications string, seq uint64) func(*native.NativePosition) {
	return func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, seq, seq, notifications, seq
	}
}

// A running positions reader's pull of one delivery, answered by a handled write, loses that
// delivery on the way, and nothing is written to envoy_session_positions after it. Within a minute
// of the owner's clock the reader reads its bucket's stream again at the leader (store's
// bucketCheckEvery), and, below the last sequence that read answers for a whole pull with no
// delivery, resets its durable and counts the write's receipt once, within its recovery.
func TestARunningPositionsReaderCountsAWriteWhoseDeliveryWasLostWithinAMinute(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_positions", 0, partitions)
	notifications := w.streamID(t, bus.Stream)
	fake := clocktest.New(time.Now())
	cfg := config(0, holderA)
	cfg.Clock = fake
	owner, _, proxy := w.acquire(t, 0, cfg)
	reader, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's positions reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	context := w.positionWriter(t, sid, ctxN(1))
	written, lost := w.loseWrite(t, proxy, native.PositionsBucket, func() uint64 { return context.write(t, handledAt(notifications, 1)) })
	if got := reader.Position(); got.Seq >= written {
		t.Fatalf("the reader took envoy_session_positions through %d, past the write at %d whose delivery was lost", got.Seq, written)
	}

	fake.Advance(time.Minute)
	withinRecovery(t, "the receipt of the write whose delivery was lost", lost, func() bool { return reader.Receipts() > 0 })
	if got := reader.Position().Seq; got != written {
		t.Errorf("the reader stands at %d, want %d, at the write whose delivery was lost", got, written)
	}
	if got := reader.Receipts(); got != 1 {
		t.Errorf("the reader counted %d receipts, want 1, of the write whose delivery was lost", got)
	}
}

// steadyWrites is how many presence writes an absence check must end within.
const steadyWrites = 100

// Under steady presence writes each check of absence still ends: it reads envoy_presence's last
// sequence once, and the reader reaches that sequence while later writes keep the stream's tail
// ahead of it. Another session stores its presence before each delivery that answers one of the
// reader's pulls of one delivery crosses to the owner, and before each read of envoy_presence's
// last sequence the owner sends reaches the leader, so each such read answers a sequence past
// every delivery the reader has taken. The check begins while the reader's pulls of one delivery
// are held back, so the reader stands below the last sequence the check reads and the check waits
// for it; the pulls cross once the reader has reset its durable for that wait. The owner's check
// ends before steadyWrites such writes have been stored, after which they stop.
func TestAnAbsenceCheckEndsUnderSteadyPresenceWrites(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	steady := sessionOf(t, "ses_steady", 1, partitions)
	w.putPresence(t, steady, "instance-a")
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	durable := scan.ReaderDurable(native.PresenceBucket, 0)
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, durable, store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: partitions, ScopePermits: native.ScopePermits}, protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	// A reader that takes the last sequence the check reads before the check waits for it ends the
	// check at once, whatever the check does after each delivery.
	pull := "$JS.API.CONSUMER.MSG.NEXT.KV_" + native.PresenceBucket + "." + durable
	held := proxy.Withhold(pull, `"batch":1`)
	testwait.Receive(t, "a pull of the reader, held back", held.Held())

	ctx := testnats.Context(t)
	key, raw := presenceRecord(t, steady, "instance-a")
	kv := w.bucket(t, native.PresenceBucket)
	var stored atomic.Int64
	failed := make(chan error, 1)
	write := func() bool {
		if stored.Load() >= steadyWrites {
			return false
		}
		if _, err := kv.Put(ctx, key, raw); err != nil {
			select {
			case failed <- err:
			default:
			}
			return false
		}
		stored.Add(1)
		return true
	}
	deliveries := proxy.RewriteAnswers(pull, `"batch":1`, func(answer testnats.Answer) testnats.Answer {
		// A pull's status answer carries no payload.
		if len(answer.Data) > 0 {
			write()
		}
		return answer
	})
	info := "$JS.API.STREAM.INFO.KV_" + native.PresenceBucket
	read := proxy.Withhold(info, "")
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		defer func() { read.Release() }()
		for {
			select {
			case <-stop:
				return
			case <-read.Held():
			}
			if !write() {
				return
			}
			// The owner sends its next read only once this one is answered, so with the next hold
			// in force before this read crosses, no read crosses unheld.
			next := proxy.Withhold(info, "")
			read.Release()
			read = next
		}
	}()
	halt := sync.OnceFunc(func() {
		close(stop)
		<-stopped
		deliveries.Release()
	})
	t.Cleanup(halt)

	proxy.TakeSubjects(t)
	type answer struct {
		err    error
		stored int64
	}
	checks := make(chan answer, 1)
	go func() {
		_, err := reader.CheckAbsence(testnats.Context(t), core, time.Now())
		checks <- answer{err, stored.Load()}
	}()
	// A reader resets its durable after a pull with no delivery only while it stands below a last
	// sequence the leader answered (store's reader.behind): the one the check waits for, since the
	// reader reads its bucket's stream itself only each minute or at a restore signal.
	reset := "$JS.API.CONSUMER.RESET.KV_" + native.PresenceBucket + "." + durable
	testwait.Until(t, "the reader's reset of its durable while the check waits", func() (bool, bool) {
		waits := slices.Contains(proxy.TakeSubjects(t), reset)
		return waits, waits
	})
	held.Release()
	check := testwait.Receive(t, "the absence check", checks)
	halt()
	select {
	case err := <-failed:
		t.Fatalf("a steady presence write: %v", err)
	default:
	}
	if check.err != nil {
		t.Fatalf("the absence check: %v", check.err)
	}
	if check.stored >= steadyWrites {
		t.Fatalf("the absence check ended only once the %d steady presence writes had stopped", check.stored)
	}
}

// positionWriter stores a native context's positions in envoy_session_positions as a session's
// library does, each write from the one before it, under the key n.<pkey> of its session and
// context.
type positionWriter struct {
	w        *world
	kv       jetstream.KeyValue
	key      string
	position native.NativePosition
}

// positionWriter is a writer of sid's context ctx's positions, registered at sequence 1 of
// ENVOY_NOTIFICATIONS as the rig identifies it now.
func (w *world) positionWriter(t *testing.T, sid, ctx string) *positionWriter {
	t.Helper()
	key, err := native.NativePositionKey(sid, ctx)
	if err != nil {
		t.Fatalf("the position key of %s/%s: %v", sid, ctx, err)
	}
	registrationStream := sha256.Sum256([]byte(w.streamID(t, bus.Stream)))
	return &positionWriter{w: w, kv: w.bucket(t, native.PositionsBucket), key: key, position: native.NativePosition{
		MailboxStreamID:    w.streamID(t, native.MailboxStream),
		MailboxSubject:     mailboxOf(t, sid, ctx),
		RegistrationSeq:    1,
		RegistrationStream: hex.EncodeToString(registrationStream[:]),
		Outcome:            native.OutcomeRegistered,
	}}
}

// write stores the position change makes of the last one, and returns its revision.
func (p *positionWriter) write(t *testing.T, change func(*native.NativePosition)) uint64 {
	t.Helper()
	change(&p.position)
	raw, err := native.EncodeNativePosition(p.position)
	if err != nil {
		t.Fatalf("encode the position %+v: %v", p.position, err)
	}
	revision, err := p.kv.Put(testnats.Context(t), p.key, raw)
	if err != nil {
		t.Fatalf("store the position of %s: %v", p.key, err)
	}
	return revision
}

// The receipt series counts a receipt for each write whose outcome is handled and that raises
// read_seq, mailbox_seq or both, a handled copy from another mailbox, which raises only read_seq and
// source_seq, included; none for a handled write that raises neither, nor for a repeat-only write,
// whose rise of repeats counts as delivered again; a refused receipt for a refused write; and
// nothing of either for an accounted write, which handles nothing, whether it advances read_seq past
// copies the merged view excludes or moves only the watermark, nor for a registered write, which
// sets read_seq to 0, nor for a write of another partition's session, whose mailbox subject names
// it, nor for a position stored under another context's key. A handled position the bucket held
// before the reader's first start counts nothing: the reader starts past the bucket's last
// sequence. Each row's write is followed by a repeat-only write of a fence context of the
// partition, one more delivery again, so the row reads the counts once the reader has read past its
// write.
func TestTheReceiptSeriesCountsEachHandledWriteThatRaisesAPosition(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sidA := sessionOf(t, "ses_receipts", 0, partitions)
	sidB := sessionOf(t, "ses_receipts", 1, partitions)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	notifications := w.streamID(t, bus.Stream)
	context := w.positionWriter(t, sidA, ctxN(1))
	retained := context.write(t, func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 5, 5, notifications, 5
	})
	reader, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's position reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	// The first row's write replaces the handled one: the rows wait until the reader has read or
	// started past it, so a reader that starts below it reads it.
	fanouttest.AwaitReaderDelivered(t, w.ops, native.PositionsBucket, 0, retained)

	fence := w.positionWriter(t, sidA, ctxN(9))
	// misfiled stores context 4's position under context 3's key.
	misfiled := w.positionWriter(t, sidA, ctxN(3))
	misfiled.position.MailboxSubject = mailboxOf(t, sidA, ctxN(4))
	var receipts, refused, again uint64
	for _, row := range []struct {
		name             string
		writer           *positionWriter
		change           func(*native.NativePosition)
		receipt, refusal bool
		deliveredAgain   uint64
	}{
		{
			name: "a handled write that raises read_seq and mailbox_seq counts a receipt", writer: context, receipt: true,
			change: func(p *native.NativePosition) {
				p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceSeq = native.OutcomeHandled, 6, 6, 6
			},
		},
		{
			name: "a handled write that raises mailbox_seq alone counts a receipt", writer: context, receipt: true,
			change: func(p *native.NativePosition) { p.Outcome, p.MailboxSeq, p.SourceSeq = native.OutcomeHandled, 7, 7 },
		},
		{
			name: "a handled copy from another mailbox, raising only read_seq and source_seq, counts a receipt", writer: context, receipt: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq, p.SourceSeq = native.OutcomeHandled, 8, 8 },
		},
		{
			name: "a handled write that raises neither counts none", writer: context,
			change: func(p *native.NativePosition) { p.Outcome = native.OutcomeHandled },
		},
		{
			name: "a repeat-only write counts no receipt, and the rise of repeats counts as delivered again", writer: context, deliveredAgain: 2,
			change: func(p *native.NativePosition) { p.Outcome, p.Repeats = native.OutcomeRepeat, p.Repeats+2 },
		},
		{
			name: "a refused write counts a refused receipt and no receipt", writer: context, refusal: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq, p.MailboxSeq = native.OutcomeRefused, 9, 9 },
		},
		{
			name: "an accounted write that advances read_seq past copies the merged view excludes counts neither a receipt nor a refused receipt", writer: context,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeAccounted, 12 },
		},
		{
			name: "an accounted write that moves only accounted_seq and accounted_at counts neither a receipt nor a refused receipt", writer: context,
			change: func(p *native.NativePosition) {
				p.Outcome, p.AccountedSeq, p.AccountedAt = native.OutcomeAccounted, 10, time.Date(2026, 12, 11, 21, 58, 3, 500000000, time.UTC)
			},
		},
		{
			name: "a registered write, read_seq 0 with mailbox_seq and the source kept, counts neither a receipt nor a refused receipt", writer: context,
			change: func(p *native.NativePosition) {
				p.Outcome, p.RegistrationSeq, p.ReadSeq = native.OutcomeRegistered, 20, 0
			},
		},
		{
			name: "a handled write after the registered one, raising read_seq from 0, counts a receipt", writer: context, receipt: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeHandled, 1 },
		},
		{
			name: "a write of another partition's session counts nothing", writer: w.positionWriter(t, sidB, ctxN(1)),
			change: func(p *native.NativePosition) {
				p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq, p.Repeats = native.OutcomeHandled, 3, 3, notifications, 3, 4
			},
		},
		{
			name: "a position stored under another context's key counts nothing", writer: misfiled,
			change: func(p *native.NativePosition) {
				p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq, p.Repeats = native.OutcomeHandled, 3, 3, notifications, 3, 4
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.writer.write(t, row.change)
			if row.receipt {
				receipts++
			}
			if row.refusal {
				refused++
			}
			again += row.deliveredAgain
			fence.write(t, func(p *native.NativePosition) { p.Outcome, p.Repeats = native.OutcomeRepeat, p.Repeats+1 })
			again++
			testwait.Until(t, "the reader's read of the fence context's write after the row's", func() (uint64, bool) {
				got := reader.DeliveredAgain()
				return got, got >= again
			})
			if got := reader.Receipts(); got != receipts {
				t.Errorf("receipts = %d, want %d", got, receipts)
			}
			if got := reader.RefusedReceipts(); got != refused {
				t.Errorf("refused receipts = %d, want %d", got, refused)
			}
			if got := reader.DeliveredAgain(); got != again {
				t.Errorf("delivered again = %d, want %d", got, again)
			}
			receipts, refused, again = reader.Receipts(), reader.RefusedReceipts(), reader.DeliveredAgain()
		})
	}
}

// The bucket keeps one message a key, so a write the next write of its key replaces before the
// reader pulls is never read. The reader reads a handled write at read_seq 3 and mailbox_seq 3 under
// registration 1, then its pull is held while the client writes its key twice, and let go:
//   - a registered write under registration 20 and a handled one at read_seq 1: the handled write
//     is weighed against the new registration's 0, not the 3 the reader read under registration 1,
//     and counts one receipt;
//   - a registered write under a new mailbox stream and a handled one at mailbox_seq 1 and
//     read_seq 1: both cursors are weighed against 0, and it counts one receipt;
//   - a handled write at read_seq 4 and one at read_seq 5 under registration 1: the record shows
//     the second alone, and the reader counts one receipt for the two.
func TestAHandledWriteAfterAReplacedWriteIsWeighedAgainstItsOwnRegistration(t *testing.T) {
	for _, row := range []struct {
		name   string
		writes []func(*native.NativePosition)
	}{
		{"a new registration whose registered write was replaced", []func(*native.NativePosition){
			func(p *native.NativePosition) {
				p.Outcome, p.RegistrationSeq, p.ReadSeq = native.OutcomeRegistered, 20, 0
			},
			func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeHandled, 1 },
		}},
		{"a new mailbox stream whose registered write was replaced", []func(*native.NativePosition){
			func(p *native.NativePosition) {
				p.Outcome, p.MailboxStreamID, p.RegistrationSeq, p.ReadSeq, p.MailboxSeq = native.OutcomeRegistered, "mailboxes-restored", 21, 0, 0
			},
			func(p *native.NativePosition) { p.Outcome, p.ReadSeq, p.MailboxSeq = native.OutcomeHandled, 1, 1 },
		}},
		{"a handled write replaced by the next under one registration", []func(*native.NativePosition){
			func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeHandled, 4 },
			func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeHandled, 5 },
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			const partitions = 1
			sid := sessionOf(t, "ses_replaced", 0, partitions)
			owner, _, proxy := w.acquire(t, 0, config(0, holderA))
			durable := scan.ReaderDurable(native.PositionsBucket, 0)
			reader, err := owner.ReadPositions(testnats.Context(t), partitions, durable, store.ReaderPosition{})
			if err != nil {
				t.Fatalf("the owner's position reader: %v", err)
			}
			t.Cleanup(reader.Stop)
			context := w.positionWriter(t, sid, ctxN(1))
			notifications := w.streamID(t, bus.Stream)
			context.write(t, func(p *native.NativePosition) {
				p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 3, 3, notifications, 3
			})
			testwait.Until(t, "the reader's receipt of the handled write at read_seq 3", func() (uint64, bool) {
				got := reader.Receipts()
				return got, got >= 1
			})

			held := proxy.Withhold("$JS.API.CONSUMER.MSG.NEXT.KV_"+native.PositionsBucket+"."+durable, "")
			testwait.Receive(t, "a pull of the reader, held back", held.Held())
			for _, change := range row.writes {
				context.write(t, change)
			}
			held.Release()
			fence := w.positionWriter(t, sid, ctxN(9))
			fence.write(t, func(p *native.NativePosition) { p.Outcome, p.Repeats = native.OutcomeRepeat, p.Repeats+1 })
			testwait.Until(t, "the reader's read of the fence context's write after the held writes", func() (uint64, bool) {
				got := reader.DeliveredAgain()
				return got, got >= 1
			})
			if got := reader.Receipts(); got != 2 {
				t.Errorf("receipts = %d, want 2: one for the handled write at read_seq 3 and one for the last held write", got)
			}
		})
	}
}

// A native position that records its context as activated, activated: true, decodes through the
// positions reader as the same position without the member, and fan-out decides nothing by it. Two
// contexts of a session of the reader's partition take the same writes, one with the member wherever
// the record admits it and one without. Each write of either moves the reader's weighed write to it
// and counts, against its key's position before it, what its row names: a receipt for a handled
// write that raises read_seq and mailbox_seq, none for one that raises neither, a receipt for a
// handled copy from another mailbox, the rise of repeats as delivered again, a refused receipt for a
// refused write, nothing for an accounted write, a receipt for a handled write under a later
// registration whose registered write the bucket replaced, at a read_seq below the last, nothing for
// a registered write, which leaves the member out, a receipt for the handled write after it, and one
// for a handled write under a new mailbox stream at mailbox_seq 1 with read_seq unchanged. The same
// writes of a session of the other partition, and of a position stored under another context's key,
// count nothing and move no weighed write. The test puts the member onto the record's encoding
// itself, as its last member, the form a library that writes it stores: native.EncodeNativePosition
// decodes what it encodes, so through it a build whose decoder refuses the member would fail the
// write rather than show what its reader does with the stored record.
func TestAnActivatedPositionIsReadAsTheSamePositionWithoutTheMember(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sidA := sessionOf(t, "ses_activated", 0, partitions)
	sidB := sessionOf(t, "ses_activated", 1, partitions)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	notifications := w.streamID(t, bus.Stream)
	reader, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's position reader: %v", err)
	}
	t.Cleanup(reader.Stop)

	type pair struct{ plain, activated *positionWriter }
	own := pair{plain: w.positionWriter(t, sidA, ctxN(1)), activated: w.positionWriter(t, sidA, ctxN(2))}
	other := pair{plain: w.positionWriter(t, sidB, ctxN(1)), activated: w.positionWriter(t, sidB, ctxN(2))}
	misfiled := pair{plain: w.positionWriter(t, sidA, ctxN(3)), activated: w.positionWriter(t, sidA, ctxN(5))}
	misfiled.plain.position.MailboxSubject = mailboxOf(t, sidA, ctxN(4))
	misfiled.activated.position.MailboxSubject = mailboxOf(t, sidA, ctxN(6))

	type decision struct {
		receipts, refused, again uint64
		weighed                  bool
	}
	decide := func(t *testing.T, writer *positionWriter, change func(*native.NativePosition), activated bool) decision {
		t.Helper()
		change(&writer.position)
		raw, err := native.EncodeNativePosition(writer.position)
		if err != nil {
			t.Fatalf("encode the position %+v: %v", writer.position, err)
		}
		if activated {
			raw = append(raw[:len(raw)-1], `,"activated":true}`...)
		}
		receipts, refused, again := reader.Receipts(), reader.RefusedReceipts(), reader.DeliveredAgain()
		seq, err := writer.kv.Put(testnats.Context(t), writer.key, raw)
		if err != nil {
			t.Fatalf("store the position %s under %s: %v", raw, writer.key, err)
		}
		testwait.Until(t, fmt.Sprintf("the reader's read of the write at %d", seq), func() (uint64, bool) {
			got := reader.Position().Seq
			return got, got >= seq
		})
		return decision{
			receipts: reader.Receipts() - receipts,
			refused:  reader.RefusedReceipts() - refused,
			again:    reader.DeliveredAgain() - again,
			weighed:  reader.Weighed() == seq,
		}
	}

	for _, row := range []struct {
		name      string
		writers   pair
		activated bool
		change    func(*native.NativePosition)
		want      decision
	}{
		{
			name: "a handled write that raises read_seq and mailbox_seq counts a receipt", writers: own, activated: true,
			change: handledAt(notifications, 3),
			want:   decision{receipts: 1, weighed: true},
		},
		{
			name: "a handled write that raises neither counts none", writers: own, activated: true,
			change: func(p *native.NativePosition) { p.Outcome = native.OutcomeHandled },
			want:   decision{weighed: true},
		},
		{
			name: "a handled copy from another mailbox, raising only read_seq and source_seq, counts a receipt", writers: own, activated: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq, p.SourceSeq = native.OutcomeHandled, 4, 4 },
			want:   decision{receipts: 1, weighed: true},
		},
		{
			name: "a repeat-only write counts its rise of repeats as delivered again", writers: own, activated: true,
			change: func(p *native.NativePosition) { p.Outcome, p.Repeats = native.OutcomeRepeat, p.Repeats+2 },
			want:   decision{again: 2, weighed: true},
		},
		{
			name: "a refused write counts a refused receipt", writers: own, activated: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq, p.MailboxSeq = native.OutcomeRefused, 5, 5 },
			want:   decision{refused: 1, weighed: true},
		},
		{
			name: "an accounted write that advances read_seq counts nothing", writers: own, activated: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeAccounted, 6 },
			want:   decision{weighed: true},
		},
		{
			name: "a handled write under registration 20 whose registered write the bucket replaced, at a read_seq below the last, counts a receipt", writers: own, activated: true,
			change: func(p *native.NativePosition) { p.Outcome, p.RegistrationSeq, p.ReadSeq = native.OutcomeHandled, 20, 2 },
			want:   decision{receipts: 1, weighed: true},
		},
		{
			name: "a registered write under registration 30, read_seq 0, leaves the member out and counts nothing", writers: own,
			change: func(p *native.NativePosition) {
				p.Outcome, p.RegistrationSeq, p.ReadSeq = native.OutcomeRegistered, 30, 0
			},
			want: decision{weighed: true},
		},
		{
			name: "a handled write after the registered one, raising read_seq from 0, counts a receipt", writers: own, activated: true,
			change: func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeHandled, 1 },
			want:   decision{receipts: 1, weighed: true},
		},
		{
			name: "a handled write under a new mailbox stream at mailbox_seq 1, read_seq unchanged, counts a receipt", writers: own, activated: true,
			change: func(p *native.NativePosition) {
				p.Outcome, p.MailboxStreamID, p.MailboxSeq = native.OutcomeHandled, "mailboxes-restored", 1
			},
			want: decision{receipts: 1, weighed: true},
		},
		{
			name: "a write of another partition's session counts nothing", writers: other, activated: true,
			change: func(p *native.NativePosition) {
				handledAt(notifications, 3)(p)
				p.Repeats = 4
			},
		},
		{
			name: "a position stored under another context's key counts nothing", writers: misfiled, activated: true,
			change: func(p *native.NativePosition) {
				handledAt(notifications, 3)(p)
				p.Repeats = 4
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := decide(t, row.writers.plain, row.change, false); got != row.want {
				t.Errorf("the write without the member decided %+v, want %+v", got, row.want)
			}
			if got := decide(t, row.writers.activated, row.change, row.activated); got != row.want {
				t.Errorf("the same write with the member where the row has it (%t) decided %+v, want %+v", row.activated, got, row.want)
			}
		})
	}
}

// setIdentity sets stream's identity in its metadata to identity, or takes it out where identity is
// "", as the operator: a stand-in for a bucket provisioning made with no identity, or for the new
// identity a restore writes.
func (w *world) setIdentity(t *testing.T, stream, identity string) {
	t.Helper()
	js := w.ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	cfg := s.CachedInfo().Config
	metadata := map[string]string{}
	for key, value := range cfg.Metadata {
		if key != bus.StreamIDMetadataKey {
			metadata[key] = value
		}
	}
	if identity != "" {
		metadata[bus.StreamIDMetadataKey] = identity
	}
	cfg.Metadata = metadata
	if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("set %s's identity to %q: %v", stream, identity, err)
	}
}

// An owner reads a bucket only under its stream's identity: with envoy_presence's or
// envoy_session_positions' identity taken out of its stream's metadata, the owner's reader of it
// refuses to start, naming the bucket.
func TestAReaderRefusesABucketWithNoIdentity(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	w.setIdentity(t, "KV_"+native.PresenceBucket, "")
	w.setIdentity(t, "KV_"+native.PositionsBucket, "")
	if r, err := owner.ReadPresence(testnats.Context(t), readerPartitions, scan.ReaderDurable(native.PresenceBucket, 0), store.ReaderPosition{}); err == nil {
		r.Stop()
		t.Errorf("the presence reader started on a bucket with no identity")
	} else if !strings.Contains(err.Error(), native.PresenceBucket) {
		t.Errorf("the presence reader refused with %q, which names no %s", err, native.PresenceBucket)
	}
	if r, err := owner.ReadPositions(testnats.Context(t), readerPartitions, scan.ReaderDurable(native.PositionsBucket, 0), store.ReaderPosition{}); err == nil {
		r.Stop()
		t.Errorf("the positions reader started on a bucket with no identity")
	} else if !strings.Contains(err.Error(), native.PositionsBucket) {
		t.Errorf("the positions reader refused with %q, which names no %s", err, native.PositionsBucket)
	}
}

// A reader compares the position its checkpoint recorded only under its own identity, and only at
// or below its bucket's last sequence: a handled position stored before the reader starts counts no
// receipt when the recorded position names another identity of envoy_session_positions, or names
// its identity past the bucket's last sequence, as a restore leaves it, since the reader then starts
// past the bucket's last sequence as with no checkpoint; and counts one when the recorded position
// names the bucket's own identity at a sequence before it.
func TestAReaderComparesItsRecordedPositionOnlyUnderItsIdentity(t *testing.T) {
	w := startWorld(t)
	const partitions = 2
	sid := sessionOf(t, "ses_identity", 0, partitions)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	context := w.positionWriter(t, sid, ctxN(1))
	notifications := w.streamID(t, bus.Stream)
	context.write(t, func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 5, 5, notifications, 5
	})
	identity := w.streamID(t, "KV_"+native.PositionsBucket)
	durable := scan.ReaderDurable(native.PositionsBucket, 0)
	stored, err := w.bucket(t, native.PositionsBucket).Get(testnats.Context(t), context.key)
	if err != nil {
		t.Fatalf("read the stored position: %v", err)
	}

	other, err := owner.ReadPositions(testnats.Context(t), partitions, durable, store.ReaderPosition{StreamID: "positions-before-a-restore", Seq: 0})
	if err != nil {
		t.Fatalf("the positions reader under another recorded identity: %v", err)
	}
	if got := other.Position(); got != (store.ReaderPosition{StreamID: identity, Seq: stored.Revision()}) {
		t.Errorf("under another recorded identity the reader starts at %+v, want past the bucket's last sequence %d under %s", got, stored.Revision(), identity)
	}
	other.Stop()
	if got := other.Receipts(); got != 0 {
		t.Errorf("under another recorded identity the reader counted %d receipts of a position stored before it, want none", got)
	}

	restored, err := owner.ReadPositions(testnats.Context(t), partitions, durable, store.ReaderPosition{StreamID: identity, Seq: stored.Revision() + 5})
	if err != nil {
		t.Fatalf("the positions reader past the bucket's last sequence: %v", err)
	}
	if got := restored.Position(); got != (store.ReaderPosition{StreamID: identity, Seq: stored.Revision()}) {
		t.Errorf("with its recorded position past the bucket's last sequence %d the reader starts at %+v, want at that last sequence", stored.Revision(), got)
	}
	restored.Stop()

	// A durable no reader has pulled, so no pull of the stopped reader takes its deliveries.
	own, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 1), store.ReaderPosition{StreamID: identity, Seq: stored.Revision() - 1})
	if err != nil {
		t.Fatalf("the positions reader under its own recorded identity: %v", err)
	}
	t.Cleanup(own.Stop)
	testwait.Until(t, "the receipt of the position after the recorded one", func() (uint64, bool) {
		got := own.Receipts()
		return got, got == 1
	})
}
