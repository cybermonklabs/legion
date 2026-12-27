//go:build natslive

// The repair of an in-place recovery after a restore of envoy_fanout: the owner reads its
// partition's context, authority and wake keys at a witnessed checkpoint and makes them what its
// own state holds before any successor can read them. Each test keeps its stores on disk: its
// claim rests on a snapshot and restore.

package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// repairFixture is partition 1's routed owner A on a fixed clock with its own context registered
// and committed at first, a snapshot of envoy_fanout taken then, and a second context N of the same
// session registered and committed after the snapshot, at through.
type repairFixture struct {
	r      *restoreRig
	o      *confirmingOwner
	at     *pointClock
	n      *fanouttest.HeadContext
	nKey   string
	nValue []byte
	snap   testnats.StreamSnapshot
}

// newRepairFixture builds the fixture; beforeSnapshot, where not nil, runs just before the
// snapshot of envoy_fanout.
func newRepairFixture(t *testing.T, beforeSnapshot func(*repairFixture)) *repairFixture {
	t.Helper()
	f := &repairFixture{r: startRestoreRig(t), at: &pointClock{at: time.Now().UTC()}}
	f.o = confirmingOwnerOf(t, f.r.world, f.configure, reconnecting()...)
	f.o.decideThrough(t, f.o.c.Register(restoreTopic))
	first := f.r.publish(t, restoreTopic, bus.Stream)
	f.o.decide(t, first)
	repairCommit(t, f.o.owner)
	if beforeSnapshot != nil {
		beforeSnapshot(f)
	}
	f.snap = f.r.snapshot(t, stateStream)
	f.n = f.o.heads.Context(f.o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
	f.n.Register(restoreTopic)
	subject, err := native.ContextSubject(f.n.SID, f.n.Ctx)
	if err != nil {
		t.Fatalf("setup: N's head subject: %v", err)
	}
	f.o.decideOnThrough(t, subject, f.r.lastSeq(t, bus.Stream))
	through := f.r.publish(t, restoreTopic, bus.Stream)
	f.o.decide(t, through)
	repairCommit(t, f.o.owner)
	f.nKey = store.ContextPrefix(1) + f.n.SID + "." + f.n.Ctx
	var present bool
	if f.nValue, _, present = f.r.stateAt(t, f.nKey); !present {
		t.Fatal("setup: N has no committed context key")
	}
	return f
}

// configure is the fixture's owner configuration: its fixed clock, so no presence or absence clock
// rewrites a context key, and no interval commit or fence refresh during the test.
func (f *repairFixture) configure(cfg scan.Config) scan.Config {
	cfg.Clock, cfg.CheckpointEvery, cfg.FenceRefreshEvery, cfg.Batch = f.at.clock(), time.Hour, time.Hour, 10000
	return cfg
}

// restore restores envoy_fanout from the fixture's snapshot under a writer hold A survives, which
// removes N's key.
func (f *repairFixture) restore(t *testing.T, name string) listenerwire.RecoveryLink {
	t.Helper()
	link := f.r.restore(t, stateStream, f.snap, "state-"+name, "repair-"+name)
	f.r.holdRenewedWriter(t, f.o.conn, f.o.proxy, 1, holderA, f.o.owner.Term())
	if _, _, present := f.r.stateAt(t, f.nKey); present {
		t.Fatal("setup: the restore did not remove N's key")
	}
	return link
}

func repairCommit(t *testing.T, p *scan.Partition) {
	t.Helper()
	if err := p.CommitStep(testnats.Context(t)); err != nil {
		t.Fatalf("setup: commit the partition's state: %v", err)
	}
}

func repairFinish(t *testing.T, p *scan.Partition) {
	t.Helper()
	for done := false; !done; {
		var err error
		if done, err = p.RebuildStep(testnats.Context(t)); err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("setup: finish the rebuild in place: %v", err)
		}
	}
}

// valueAt reads key of envoy_fanout at its leader, and whether it holds a value: a purge's marker
// stays on the key's subject until its Nats-TTL ends, and holds none.
func valueAt(t *testing.T, w *world, key string) ([]byte, bool) {
	t.Helper()
	msg, err := w.ops.Leader(stateStream).LastBySubject(testnats.Context(t), stateStream, stateSubject(key))
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read %s at envoy_fanout's leader: %v", key, err)
	}
	if natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return nil, false
	}
	return msg.Data, true
}

// repairSession is a session of partition of two whose id sorts before every sid(n), so its
// context keys sort before the fixtures' own.
func repairSession(t *testing.T, partition uint32) string {
	t.Helper()
	for n := range 10000 {
		if candidate := fmt.Sprintf("ses_0000_%d", n); native.FanoutPartition(candidate, 2) == partition {
			return candidate
		}
	}
	t.Fatal("setup: no session of the partition")
	return ""
}

func requireRepairN(t *testing.T, f *repairFixture) {
	t.Helper()
	if value, _, present := f.r.stateAt(t, f.nKey); !present || !bytes.Equal(value, f.nValue) {
		t.Errorf("N's context key is %s (present %t) after A's repair; want %s, which A's state holds", value, present, f.nValue)
	}
}

// An ordinary commit lands above the restore's restored_through before the owner reads the restore,
// so the recovery owes no rebuild of its own, and the repair still runs, at the commit after the
// rebuild. That commit's repair batch is refused once without stopping A; N stays absent, and the
// retry stores N before A drains and B takes over.
func TestAnInPlaceRepairAboveTheRestoredCheckpointRetriesItsRefusedClosingBatch(t *testing.T) {
	const partition = uint32(1)
	r := &restoreRig{world: startWorldOf(t, snapshotWorld, scan.Durable(partition)), records: map[uint64]protocol.ContextRecord{}}
	ctx := testnats.Context(t)
	if _, err := r.ops.JetStream(bus.Stream).CreateConsumer(ctx, bus.Stream, scan.ConsumerConfig(partition)); err != nil {
		t.Fatalf("setup: provision partition 1's durable: %v", err)
	}
	heads := fanouttest.ContextHeads(t, r.ops)
	conn, proxy := r.rig.ConnectFanout(t, 0, reconnecting()...)
	at := &pointClock{at: time.Now().UTC()}
	cfg := routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL()))
	cfg.Clock, cfg.CheckpointEvery, cfg.FenceRefreshEvery, cfg.Batch = at.clock(), 50*time.Millisecond, time.Hour, 10000
	var beforePull func() error
	cfg.BeforePull = func(context.Context) error {
		if beforePull != nil {
			return beforePull()
		}
		return nil
	}
	p, err := scan.Activate(ctx, conn, cfg, partition)
	if err != nil {
		t.Fatalf("setup: activate partition 1: %v", err)
	}
	t.Cleanup(p.Close)
	session := repairSession(t, partition)
	c := heads.Context(session, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	copyThrough := func(seq uint64) {
		t.Helper()
		for p.Settled() < seq {
			if err := p.CopyStep(ctx); err != nil {
				t.Fatalf("setup: copy through %d: %v", seq, err)
			}
		}
	}
	copyThrough(c.Register(restoreTopic))
	first := r.publish(t, restoreTopic, bus.Stream)
	copyThrough(first)
	repairCommit(t, p)
	snap := r.snapshot(t, stateStream)
	n := heads.Context(session, testScope.Scope, testScope.ReadOnly, project, "OTHER")
	copyThrough(n.Register(restoreTopic))
	through := r.publish(t, restoreTopic, bus.Stream)
	copyThrough(through)
	repairCommit(t, p)
	nKey := store.ContextPrefix(partition) + n.SID + "." + n.Ctx
	nValue, _, present := r.stateAt(t, nKey)
	if !present {
		t.Fatal("setup: N's committed key is absent")
	}
	j := r.publish(t, "notifications.team.unfollowed", bus.Stream)
	copyThrough(j)
	var link listenerwire.RecoveryLink
	hooks := 0
	beforePull = func() error {
		if hooks++; hooks == 1 {
			link = r.restore(t, stateStream, snap, "state-above-checkpoint", "repair-above-checkpoint")
			return nil
		}
		return context.Canceled
	}
	if err := p.CopyStep(ctx); !errors.Is(err, context.Canceled) || hooks < 2 {
		t.Fatalf("setup: the pull after the restore did not end empty before the next pull: %v after %d pulls", err, hooks)
	}
	beforePull = nil
	commitBeforeTheRestoreIsDetected(t, p)
	checkpoint, ok := r.checkpoint(t, partition)
	_, stored, _ := r.stateAt(t, listenerwire.CheckpointKey(partition))
	if !ok || checkpoint.SourceSeq != j || stored <= link.RestoredThrough {
		t.Fatalf("setup: J's commit is %+v (present %t) stored at %d; want J at %d stored above restored_through %d", checkpoint, ok, stored, j, link.RestoredThrough)
	}
	if _, _, present := r.stateAt(t, nKey); present {
		t.Fatal("setup: N's key is present after the restore and J's commit")
	}
	r.holdRenewedWriter(t, conn, proxy, partition, holderA, p.Term())
	if began, err := p.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("setup: the recovery in place after the detected restore began %t, %v; want a rebuild", began, err)
	}
	if checkpoint, ok := r.checkpoint(t, partition); !ok || checkpoint.OpenRebuild != nil {
		t.Fatalf("setup: the recovery above restored_through stored %+v (present %t); want no open rebuild", checkpoint, ok)
	}
	repairFinish(t, p)
	held := proxy.Withhold(stateSubject(nKey), "")
	err = p.CommitStep(ctx)
	select {
	case <-held.Held():
	default:
		t.Errorf("the closing commit after the rebuild sent no write of N's key")
	}
	held.Drop()
	if err == nil || p.Err() != nil {
		t.Errorf("the refused closing repair answered %v with the owner's stop %v; want an error that keeps the owner", err, p.Err())
	}
	if _, _, present := r.stateAt(t, nKey); present {
		t.Errorf("N's key is present after the refused repair batch")
	}
	if err := p.CommitStep(ctx); err != nil {
		t.Errorf("the closing repair's retry: %v", err)
	}
	if value, _, present := r.stateAt(t, nKey); !present || !bytes.Equal(value, nValue) {
		t.Errorf("N's key after the retry is %s (present %t); want %s before A drains", value, present, nValue)
	}
	if err := p.Drain(ctx); err != nil {
		t.Fatalf("setup: drain A: %v", err)
	}
	bConn, bProxy := r.rig.ConnectFanout(t, 1)
	cfg.Holder, cfg.Pinned, cfg.BeforePull = holderB, r.rig.KeepPinned(t, bProxy.URL()), nil
	b, err := scan.ActivateRouted(ctx, bConn, cfg, partition)
	if err != nil {
		t.Fatalf("setup: activate B after A drained: %v", err)
	}
	t.Cleanup(b.Close)
	if st := b.State().Contexts[protocol.ContextKey{Session: n.SID, Context: n.Ctx}]; st.Status != listenerwire.FanoutContextStatusRegistered {
		t.Errorf("B recovered N with status %q; want it registered", st.Status)
	}
}

// commitBeforeTheRestoreIsDetected is the owner's ordinary commit after a restore of envoy_fanout
// that its storage connection has not seen yet.
func commitBeforeTheRestoreIsDetected(t *testing.T, p *scan.Partition) {
	t.Helper()
	if err := p.CommitStep(testnats.Context(t)); err != nil {
		t.Fatalf("setup: the ordinary commit of J before the restore is detected: %v", err)
	}
}

// A repair over more keys than one batch takes commits state-only batches before the one that
// carries the checkpoint, and drops the progress queued before its witness. The restored disk
// holds 951 context keys of another session that A's state lacks, which sort before N's key, and A
// holds a sealed batch a refused commit left. The proxy holds A's batch that carries N's key, so
// the batch carrying the checkpoint fails after a state-only batch has landed: the checkpoint is
// still the witnessed restored one. B takes the partition over and recovers N, and A's next try is
// refused by the owner key B took.
func TestAnInPlaceRepairCommitsStateOnlyBatchesFirstAndDropsStaleProgress(t *testing.T) {
	var junk []string
	f := newRepairFixture(t, func(f *repairFixture) {
		ctx := testnats.Context(t)
		held := uint64(1)
		value, err := listenerwire.EncodeFanout(listenerwire.FanoutContextState{
			HoldStreamID: f.r.streamID(t, bus.Stream), HoldSeq: &held, Accepted: []string{}, Follows: []string{},
		})
		if err != nil {
			t.Fatalf("setup: encode a restored-only context: %v", err)
		}
		bucket := f.r.bucket(t, topology.FanoutStateBucket)
		other := repairSession(t, 1)
		for i := range 951 {
			key := store.ContextPrefix(1) + other + "." + fmt.Sprintf("%064x", i)
			if _, err := bucket.Put(ctx, key, value); err != nil {
				t.Fatalf("setup: store restored-only context %d: %v", i, err)
			}
			junk = append(junk, key)
		}
	})
	ctx := testnats.Context(t)
	stale := f.r.publish(t, "notifications.team.unfollowed", bus.Stream)
	f.o.decide(t, stale)
	raise := f.r.limitMessageSize(t, stateStream, 1)
	err := f.o.owner.CommitStep(ctx)
	raise()
	if !errors.Is(err, store.ErrWriteUnavailable) || f.o.owner.Err() != nil {
		t.Fatalf("setup: the refused commit that leaves a sealed batch answered %v with the owner's stop %v", err, f.o.owner.Err())
	}
	f.restore(t, "split")
	witnessed, _, present := f.r.stateAt(t, listenerwire.CheckpointKey(1))
	if !present {
		t.Fatal("setup: the restored checkpoint is absent")
	}
	held := f.o.proxy.Withhold(stateSubject(f.nKey), "")
	began, err := f.o.owner.RecoverAfterHold(ctx)
	select {
	case <-held.Held():
	default:
		t.Errorf("A's repair sent no batch carrying N's key")
	}
	if began || !errors.Is(err, store.ErrWriteUnavailable) || f.o.owner.Err() != nil {
		t.Errorf("A's held repair batch answered began %t, %v with the owner's stop %v; want its refusal with the owner running", began, err, f.o.owner.Err())
	}
	if current, _, _ := f.r.stateAt(t, listenerwire.CheckpointKey(1)); !bytes.Equal(current, witnessed) {
		t.Errorf("the checkpoint before N's batch landed is %s; want the witnessed restored checkpoint %s", current, witnessed)
	}
	if _, present := valueAt(t, f.r.world, junk[0]); present {
		t.Errorf("no state-only batch landed before N's batch: the first restored-only context is present")
	}
	// A's liveness renewals and their reads at the leader go unanswered from before B's takeover, so
	// no renewal of A meets B's renewal and stops A before its repair meets the owner key B took.
	liveness := fanouttest.LivenessSubject(store.LivenessKey(1))
	renewals := f.o.proxy.Withhold(liveness, "")
	f.o.proxy.Withhold(fanouttest.MessageGet(fanouttest.LivenessStream), fanouttest.LastRead(liveness))
	testwait.Receive(t, "setup: A's next liveness renewal to be withheld", renewals.Held())
	bConn, bProxy := f.r.rig.ConnectFanout(t, 1)
	b, err := scan.ActivateRouted(ctx, bConn, f.configure(routedConfig(holderB, f.r.rig.KeepPinned(t, bProxy.URL()))), 1)
	if err != nil {
		t.Fatalf("setup: B's takeover while A's repair is unfinished: %v", err)
	}
	t.Cleanup(b.Close)
	if st := b.State().Contexts[protocol.ContextKey{Session: f.n.SID, Context: f.n.Ctx}]; st.Status != listenerwire.FanoutContextStatusRegistered {
		t.Errorf("B recovered N with status %q; want it registered", st.Status)
	}
	held.Drop()
	before, _, _ := f.r.stateAt(t, listenerwire.CheckpointKey(1))
	if _, err := f.o.owner.RecoverAfterHold(ctx); !errors.Is(err, store.ErrStateWriteRefused) {
		t.Errorf("A's repair after B's takeover answered %v; want its stop by the owner key B took", err)
	}
	if after, _, _ := f.r.stateAt(t, listenerwire.CheckpointKey(1)); !bytes.Equal(after, before) {
		t.Errorf("A's repair after B's takeover changed the checkpoint from %s to %s", before, after)
	}
}

// A repair whose state read finds a chunk without its witness reads again from a new witness: the
// first witness's checkpoint is replaced before the retry, and the owner's turn repairs N. While the
// read is owed, a commit step moves nothing.
func TestAnInPlaceRepairWitnessesAgainAfterAChunkWithoutItsWitness(t *testing.T) {
	f := newRepairFixture(t, nil)
	ctx := testnats.Context(t)
	f.restore(t, "witness-retry")
	witnesses := f.o.proxy.RecordPublishes(stateSubject(listenerwire.CheckpointKey(1)))
	short := testnats.Answer{Header: []byte("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\nNats-UpTo-Sequence: 1\r\n\r\n")}
	own := stateSubject(store.ContextPrefix(1) + f.o.c.SID + "." + f.o.c.Ctx)
	fault := f.o.proxy.StaleAnswers("$JS.API.DIRECT.GET."+stateStream, own, 1, short)
	began, err := f.o.owner.RecoverAfterHold(ctx)
	fanouttest.RequireReplaced(t, "the repair's chunk without its witness", fault)
	if began || !errors.Is(err, store.ErrUndecided) || f.o.owner.Err() != nil {
		t.Errorf("the repair's read without its witness answered began %t, %v with the owner's stop %v; want it undecided with the owner running", began, err, f.o.owner.Err())
	}
	seen, settled, committed := f.o.owner.Seen(), f.o.owner.Settled(), f.o.owner.Committed()
	if err := f.o.owner.CommitThrough(ctx, seen+100); !errors.Is(err, store.ErrUndecided) {
		t.Errorf("the router's commit step while the repair's read is owed answered %v; want it undecided", err)
	}
	if f.o.owner.Seen() != seen || f.o.owner.Settled() != settled || f.o.owner.Committed() != committed {
		t.Errorf("the refused commit step moved seen, settled and committed from %d, %d, %d to %d, %d, %d",
			seen, settled, committed, f.o.owner.Seen(), f.o.owner.Settled(), f.o.owner.Committed())
	}
	checkpoint, _, present := f.r.stateAt(t, listenerwire.CheckpointKey(1))
	if !present {
		t.Fatal("setup: the witnessed checkpoint is absent")
	}
	if _, err := f.r.bucket(t, topology.FanoutStateBucket).Put(ctx, listenerwire.CheckpointKey(1), checkpoint); err != nil {
		t.Fatalf("setup: replace the witnessed checkpoint: %v", err)
	}
	for range 3 {
		if err := f.o.owner.Turn(ctx); err != nil {
			t.Errorf("a turn after the repair's read without its witness: %v", err)
			break
		}
		if _, _, present := f.r.stateAt(t, f.nKey); present {
			break
		}
	}
	rewrites := 0
	for _, publish := range witnesses.Publishes() {
		header := string(publish.Header)
		if strings.Contains(header, "Envoy-Checkpoint-Stream-Id:") && strings.Contains(header, "Nats-Batch-Sequence: 1\r\n") {
			rewrites++
		}
	}
	if rewrites < 2 {
		t.Errorf("the repair sent %d witness rewrites; want a new one after the read without its witness", rewrites)
	}
	requireRepairN(t, f)
}

// A routed owner's turn whose repair witness the stream refuses outright waits a retry interval
// and answers nil, the owner keeps running and keeps the accepted recovery, and a later turn
// repairs N.
func TestARefusedRepairWitnessKeepsTheRoutedOwnerAndItsRecovery(t *testing.T) {
	f := newRepairFixture(t, nil)
	ctx := testnats.Context(t)
	f.restore(t, "refused-witness")
	refused := f.o.proxy.RefuseRequests(stateSubject(listenerwire.CheckpointKey(1)), "Envoy-Checkpoint-Stream-Id:")
	if err := f.o.owner.Turn(ctx); err != nil {
		t.Errorf("the turn whose repair witness was refused answered %v; want nil", err)
	}
	refused.Release()
	if err := f.o.owner.Err(); err != nil {
		t.Errorf("the refused repair witness stopped the owner: %v", err)
	}
	if _, _, present := f.r.stateAt(t, f.nKey); present {
		t.Errorf("N's key is present before any witness was written")
	}
	for range 3 {
		if err := f.o.owner.Turn(ctx); err != nil {
			t.Errorf("a turn after the refused repair witness: %v", err)
			break
		}
		if _, _, present := f.r.stateAt(t, f.nKey); present {
			break
		}
	}
	requireRepairN(t, f)
}

// A recovery in place from a restore of ENVOY_NOTIFICATIONS alone finds envoy_fanout as the owner's
// state holds it, and writes no context or wake key whose value it leaves as it was.
func TestARepairAfterANotificationsRestoreWritesNoEqualStateKey(t *testing.T) {
	f := newRepairFixture(t, nil)
	ctx := testnats.Context(t)
	snap := f.r.snapshot(t, bus.Stream)
	f.o.heads.DetachEpoch()
	f.r.restore(t, bus.Stream, snap, "notifications-repair", "repair-notifications")
	f.o.heads.AttachNextEpochAfterBucket()
	f.r.holdRenewedWriter(t, f.o.conn, f.o.proxy, 1, holderA, f.o.owner.Term())
	before := map[string][]byte{}
	for _, key := range []string{store.ContextPrefix(1) + f.o.c.SID + "." + f.o.c.Ctx, f.nKey} {
		value, _, present := f.r.stateAt(t, key)
		if !present {
			t.Fatalf("setup: %s is absent before the recovery", key)
		}
		before[key] = value
	}
	writes := f.o.proxy.RecordPublishes(stateSubject(""))
	if err := f.o.owner.Turn(ctx); err != nil {
		t.Fatalf("setup: the turn that recovers from the notifications restore: %v", err)
	}
	if checkpoint, ok := f.r.checkpoint(t, 1); !ok || checkpoint.RecoveryID != "repair-notifications" || checkpoint.OpenRebuild != nil {
		t.Fatalf("setup: the recovery from the notifications restore stored %+v (present %t); want it closed", checkpoint, ok)
	}
	for _, publish := range writes.Publishes() {
		key := strings.TrimPrefix(publish.Subject, stateSubject(""))
		if !strings.HasPrefix(key, store.ContextPrefix(1)) && !strings.HasPrefix(key, store.WakePrefix(1)) {
			continue
		}
		after, _, present := f.r.stateAt(t, key)
		if was, known := before[key]; known && present && bytes.Equal(after, was) {
			t.Errorf("the recovery wrote %s, whose value it left as it was", key)
		}
	}
	requireRepairN(t, f)
}

// Partition 0's live visibility floor survives a restore that took its floor-only authority key
// away while the core has not applied the pass that stored it: the pass record is stored and never
// handed to the owner, and the repair writes the floor before any rebuild step or later pass.
func TestAnInPlaceRepairStoresALiveFloorWhosePassIsUndecided(t *testing.T) {
	r := startRestoreRig(t)
	ctx := testnats.Context(t)
	fanouttest.ContextHeads(t, r.ops)
	cipher := startCipher(t, project)
	cipher.dispatch.answer(project, "acme/widgets")
	conn, proxy := r.rig.ConnectFanout(t, 0, reconnecting()...)
	cfg := routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL()))
	cfg.Clock, cfg.CheckpointEvery, cfg.FenceRefreshEvery = (&pointClock{at: time.Now().UTC()}).clock(), time.Hour, time.Hour
	cfg.Authority = store.AuthorityConfig{
		Projects: []string{project}, CipherURL: cipher.url, CipherAccount: cipher.account,
		Visibility: store.NewDispatchVisibility(cipher.records.URL, staticAccount(fanouttest.ProjectRecordsToken), nil),
		PassEvery:  time.Hour,
	}
	p, err := scan.ActivateRouted(ctx, conn, cfg, 0)
	if err != nil {
		t.Fatalf("setup: activate partition 0: %v", err)
	}
	t.Cleanup(p.Close)
	snap := r.snapshot(t, stateStream)
	if err := p.Pass(ctx); err != nil {
		t.Fatalf("setup: the pass that stores the floor: %v", err)
	}
	key := store.AuthorityKey(0, project)
	floor, _, present := r.stateAt(t, key)
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutAuthorityState](floor)
	if !present || err != nil || value.FloorRevision == nil || value.PassSeq != nil {
		t.Fatalf("setup: %s holds %s (present %t), %v; want a floor-only value", key, floor, present, err)
	}
	if _, applied := p.State().Authority[project]; applied {
		t.Fatal("setup: the core applied the pass no one handed it")
	}
	r.restore(t, stateStream, snap, "state-floor", "repair-floor")
	r.holdRenewedWriter(t, conn, proxy, 0, holderA, p.Term())
	if _, _, present := r.stateAt(t, key); present {
		t.Fatal("setup: the restore kept the floor-only key")
	}
	if began, err := p.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("setup: the recovery in place began %t, %v; want a rebuild", began, err)
	}
	if _, applied := p.State().Authority[project]; applied {
		t.Fatal("setup: the recovery's start applied the undecided pass")
	}
	if got, _, present := r.stateAt(t, key); !present || !bytes.Equal(got, floor) {
		t.Errorf("%s holds %s (present %t) after the repair; want the live floor %s", key, got, present, floor)
	}
}

// The repair writes back an applied authority key and an owed wake key that the restore removed or
// changed, before any pass, wake send or rebuild step: partition 1 has no authority writer, and the
// test takes no turn.
func TestAnInPlaceRepairRestoresAppliedAuthorityAndOwedWakes(t *testing.T) {
	for _, row := range []struct {
		name     string
		restored []byte
	}{
		{name: "removed"},
		{name: "changed", restored: []byte(`{"restored":"older"}`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			ctx := testnats.Context(t)
			fanouttest.ContextHeads(t, r.ops)
			bucket := r.bucket(t, topology.FanoutStateBucket)
			session := repairSession(t, 1)
			authorityKey, wakeKey := store.AuthorityKey(1, project), store.WakeKey(1, session)
			authority, err := listenerwire.EncodeFanout(listenerwire.FanoutAuthorityState{Project: project, Keys: []string{"acme.widgets"}})
			if err != nil {
				t.Fatalf("setup: encode the applied authority: %v", err)
			}
			wake, err := listenerwire.EncodeFanout(listenerwire.FanoutWake{
				Session: session, SourceStreamID: r.streamID(t, bus.Stream),
				Wakes: []listenerwire.FanoutOwedWake{{Project: project, Kind: listenerwire.FanoutWakeKindFollowedTopic, SourceSeq: 1}},
			})
			if err != nil {
				t.Fatalf("setup: encode the owed wake: %v", err)
			}
			want := map[string][]byte{authorityKey: authority, wakeKey: wake}
			for key, value := range want {
				if _, err := bucket.Put(ctx, key, value); err != nil {
					t.Fatalf("setup: store %s before the activation: %v", key, err)
				}
			}
			conn, proxy := r.rig.ConnectFanout(t, 0, reconnecting()...)
			cfg := routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL()))
			cfg.Clock, cfg.CheckpointEvery, cfg.FenceRefreshEvery = (&pointClock{at: time.Now().UTC()}).clock(), time.Hour, time.Hour
			p, err := scan.ActivateRouted(ctx, conn, cfg, 1)
			if err != nil {
				t.Fatalf("setup: activate partition 1: %v", err)
			}
			t.Cleanup(p.Close)
			if !slices.Equal(p.State().Authority[project].Keys, []string{"acme.widgets"}) {
				t.Fatal("setup: the core holds no applied authority")
			}
			for key := range want {
				if row.restored != nil {
					if _, err := bucket.Put(ctx, key, row.restored); err != nil {
						t.Fatalf("setup: change %s before the snapshot: %v", key, err)
					}
				} else if err := bucket.Purge(ctx, key); err != nil {
					t.Fatalf("setup: remove %s before the snapshot: %v", key, err)
				}
			}
			snap := r.snapshot(t, stateStream)
			r.restore(t, stateStream, snap, "state-"+row.name, "repair-"+row.name)
			r.holdRenewedWriter(t, conn, proxy, 1, holderA, p.Term())
			if began, err := p.RecoverAfterHold(ctx); err != nil || !began {
				t.Fatalf("setup: the recovery in place began %t, %v; want a rebuild", began, err)
			}
			if got, _, present := r.stateAt(t, authorityKey); !present || !bytes.Equal(got, authority) {
				t.Errorf("%s holds %s (present %t) after the repair; want the applied %s", authorityKey, got, present, authority)
			}
			if got, _, present := r.stateAt(t, wakeKey); !present || !bytes.Equal(got, wake) {
				t.Errorf("%s holds %s (present %t) after the repair; want the owed %s", wakeKey, got, present, wake)
			}
		})
	}
}

// The repair takes a removed context's metadata from the owner's saved state, a field this
// release does not know among it, after a restore of ENVOY_MAILBOXES and envoy_fanout together.
func TestAnInPlaceRepairKeepsTheSavedMetadataOfARemovedContext(t *testing.T) {
	f := newRepairFixture(t, nil)
	ctx := testnats.Context(t)
	f.o.owner.Close()
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](f.nValue)
	if err != nil {
		t.Fatalf("setup: decode N's value: %v", err)
	}
	value.Unknown = listenerwire.FanoutUnknown{"future_metadata": `{"version":7}`}
	if f.nValue, err = listenerwire.EncodeFanout(value); err != nil {
		t.Fatalf("setup: encode N's value with a later release's field: %v", err)
	}
	bucket := f.r.bucket(t, topology.FanoutStateBucket)
	if _, err := bucket.Put(ctx, f.nKey, f.nValue); err != nil {
		t.Fatalf("setup: store N's value with a later release's field: %v", err)
	}
	conn, proxy := f.r.rig.ConnectFanout(t, 1, reconnecting()...)
	b, err := scan.ActivateRouted(ctx, conn, f.configure(routedConfig(holderB, f.r.rig.KeepPinned(t, proxy.URL()))), 1)
	if err != nil {
		t.Fatalf("setup: activate B, which reads N's value: %v", err)
	}
	t.Cleanup(b.Close)
	if err := bucket.Purge(ctx, f.nKey); err != nil {
		t.Fatalf("setup: remove N's key before the snapshots: %v", err)
	}
	states, mailboxes := f.r.snapshot(t, stateStream), f.r.snapshot(t, native.MailboxStream)
	f.r.restore(t, stateStream, states, "state-metadata", "repair-state-metadata")
	f.r.restore(t, native.MailboxStream, mailboxes, "mailboxes-metadata", "repair-mailboxes-metadata")
	f.r.holdRenewedWriter(t, conn, proxy, 1, holderB, b.Term())
	if began, err := b.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("setup: the recovery in place began %t, %v; want a rebuild", began, err)
	}
	got, _, present := f.r.stateAt(t, f.nKey)
	repaired, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](got)
	if !present || err != nil || repaired.Unknown["future_metadata"] != `{"version":7}` {
		t.Errorf("N's key after the repair is %s (present %t), %v; want the later release's field from the saved state", got, present, err)
	}
}

// A held, unread placeholder that a restore puts back after its hold healed is purged by the
// repair. The healed checkpoint is written again above the restore's restored_through, so the
// recovery owes no rebuild and rebuilds no hold.
func TestAnInPlaceRepairPurgesAPlaceholderTheRestorePutBack(t *testing.T) {
	r := startRestoreRig(t)
	ctx := testnats.Context(t)
	heads := fanouttest.ContextHeads(t, r.ops)
	conn, proxy := r.rig.ConnectFanout(t, 0, reconnecting()...)
	cfg := routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL()))
	cfg.CheckpointEvery, cfg.FenceRefreshEvery, cfg.Batch = time.Hour, time.Hour, 10000
	p, err := scan.ActivateRouted(ctx, conn, cfg, 1)
	if err != nil {
		t.Fatalf("setup: activate partition 1: %v", err)
	}
	t.Cleanup(p.Close)
	session := repairSession(t, 1)
	hand := func(seq uint64) {
		t.Helper()
		if err := p.Offer(r.storedSource(t, seq)); err != nil {
			t.Fatalf("setup: hand the owner %d: %v", seq, err)
		}
		if err := p.Turn(ctx); err != nil {
			t.Fatalf("setup: a turn at %d: %v", seq, err)
		}
	}
	headsOf := func(c *fanouttest.HeadContext) []bus.SubjectMessage {
		t.Helper()
		subject, err := native.ContextSubject(c.SID, c.Ctx)
		if err != nil {
			t.Fatalf("setup: a head subject: %v", err)
		}
		return r.messagesOn(t, bus.Stream, subject)
	}
	k := heads.Context(session, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	k.Register(backfillTopic)
	for _, msg := range headsOf(k) {
		hand(msg.Sequence)
	}
	heads.DetachEpoch()
	heads.AttachNextEpochAfterBucket()
	c := heads.Context(session, testScope.Scope, testScope.ReadOnly, project, "OTHER")
	headKey, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("setup: c's head key: %v", err)
	}
	creation, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil {
		t.Fatalf("setup: encode c's creation record: %v", err)
	}
	if _, err := r.bucket(t, native.ContextRecordsBucket).Create(ctx, headKey, creation); err != nil {
		t.Fatalf("setup: store c's creation record: %v", err)
	}
	testwait.Until(t, "setup: c's creation record to land", func() (int, bool) {
		landed := len(headsOf(c))
		return landed, landed > 0
	})
	heads.DetachEpoch()
	back := fanouttest.ContextHeads(t, r.ops)
	for _, msg := range headsOf(c) {
		hand(msg.Sequence)
	}
	if _, held := p.HoldPosition(session); !held {
		t.Fatal("setup: c's unread heads hold no hold of the session")
	}
	hand(r.publish(t, backfillTopic, bus.Stream))
	repairCommit(t, p)
	cKey := store.ContextPrefix(1) + c.SID + "." + c.Ctx
	placeholder, _, present := r.stateAt(t, cKey)
	held, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](placeholder)
	if !present || err != nil || held.HoldSeq == nil || held.Status != "" {
		t.Fatalf("setup: c's key holds %s (present %t), %v; want its held, unread placeholder", placeholder, present, err)
	}
	old := r.snapshot(t, stateStream)
	back.DetachEpoch()
	back.AttachNextEpochAfterBucket()
	testwait.Until(t, "setup: the hold to heal and its placeholder's purge to commit", func() (bool, bool) {
		if err := p.Turn(ctx); err != nil {
			t.Fatalf("setup: a turn while the hold heals: %v", err)
		}
		repairCommit(t, p)
		_, held := p.HoldPosition(session)
		_, _, present := r.stateAt(t, cKey)
		return held, !held && !present
	})
	healed, _, present := r.stateAt(t, listenerwire.CheckpointKey(1))
	if !present {
		t.Fatal("setup: no healed checkpoint")
	}
	link := r.restore(t, stateStream, old, "state-placeholder", "repair-placeholder")
	if got, _, present := r.stateAt(t, cKey); !present || !bytes.Equal(got, placeholder) {
		t.Fatalf("setup: the restore put back %s (present %t); want c's placeholder %s", got, present, placeholder)
	}
	if _, err := r.bucket(t, topology.FanoutStateBucket).Put(ctx, listenerwire.CheckpointKey(1), healed); err != nil {
		t.Fatalf("setup: write the healed checkpoint again: %v", err)
	}
	if _, stored, _ := r.stateAt(t, listenerwire.CheckpointKey(1)); stored <= link.RestoredThrough {
		t.Fatalf("setup: the healed checkpoint is stored at %d, not above restored_through %d", stored, link.RestoredThrough)
	}
	r.holdRenewedWriter(t, conn, proxy, 1, holderA, p.Term())
	if began, err := p.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("setup: the recovery in place began %t, %v; want a rebuild", began, err)
	}
	repairFinish(t, p)
	if _, held := p.HoldPosition(session); held {
		t.Fatal("setup: the rebuild in place restored c's hold")
	}
	if err := p.CommitStep(ctx); err != nil {
		t.Errorf("the closing commit after the rebuild: %v", err)
	}
	if got, present := valueAt(t, r.world, cKey); present {
		t.Errorf("c's key holds %s after the repair; want the placeholder purged before any successor starts", got)
	}
}
