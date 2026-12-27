//go:build natslive

// The restores of fan-out's two streams and of envoy_fanout, and a partition's recovery from each:
// the rebuild's start, the gap markers before later copies, the rebuild in source order with each
// position publication id mapped through the chain of recovery records, rebuild_complete after the
// rebuilt copies, and the agent-input cut mapped through the same chain.
//
// Each restore is JetStream's own stream restore of a snapshot the test takes, both made as the
// operator: a deployment's restore is the operator's, and fan-out's storage user is granted neither
// a snapshot nor a restore. Everything fan-out does, before and after, it does as its storage user.
// Each recovery record here is test-written: the test writes it into the restored stream's
// configuration with the stream's new identity, in the shared form (listenerwire.EncodeCatchup of a
// listenerwire.CatchupRecoveryRecord under listenerwire.CatchupRecoveryMetadataPrefix), before any
// writer resumes, as a restore does.
//
// The rebuild's core decides each rebuilt source by the state it holds: the state as of the
// checkpoint its owner recovered. No context of these tests follows or unfollows a topic between a
// rebuilt source and that checkpoint, so that state is the follow state at each rebuilt source's
// position. The read of the follow state at an earlier position, which decides a rebuilt source
// across such a change, waits on the context record's redesign.

package store_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// restoreTopic is the topic the restore tests' contexts follow and their sources take.
const restoreTopic = "notifications.team.alpha"

// restoreRig is a world whose partition 0 is owned in turn by the replicas of a test, each through
// a partitionArm, with the values of the context records the test stored and the agent-input cut
// every core of the test decides by.
type restoreRig struct {
	*world
	records map[uint64]protocol.ContextRecord
	cut     *protocol.Position
}

// startRestoreRig starts a world on disk, since each case that restores a store rests its claim on
// a snapshot and restore (fanouttest.FileStoreSnapshot).
func startRestoreRig(t *testing.T) *restoreRig {
	t.Helper()
	return &restoreRig{world: startWorldOf(t, snapshotWorld), records: map[uint64]protocol.ContextRecord{}}
}

// partitionArm is a partition owner's arm as these tests play it, and the store.RebuildArm a
// rebuild hands each source: it decides each source with its core, a source on a writer's lane
// with the header block it reads again on blocks (store.DecideLaneSource), as RebuildArm says, and
// stores every copy and marker the core owes with its copy writer, in the order owed. It fills a
// context record's value from records, the values the test gave the records it stored, since the
// adapter of the stored context record waits on the record's redesign. decided is each source it
// decided, in order, and stored each write it stored, with the sequence its store answered.
type partitionArm struct {
	cw      *store.CopyWriter
	core    *protocol.Partition
	blocks  store.LaneBlocks
	records map[uint64]protocol.ContextRecord
	decided []uint64
	stored  []storedWrite
	owed    []owedEnd
}

type owedEnd struct {
	end      store.EndPhase
	unmarked []protocol.ContextKey
}

// storedWrite is a write a partitionArm stored and the sequence of ENVOY_MAILBOXES its store
// answered: a duplicate's is the sequence of the message the stream holds under its id.
type storedWrite struct {
	write protocol.Write
	seq   uint64
}

func (a *partitionArm) Process(ctx context.Context, src protocol.Source) error {
	if rec, ok := a.records[src.Seq]; ok && strings.HasPrefix(src.Subject, native.ContextPrefix) {
		src.Context = &rec
	}
	var result protocol.Result
	var err error
	if protocol.OnWriterLane(protocol.Classify(src.Subject)) {
		result, err = store.DecideLaneSource(ctx, a.blocks, a.core, src)
	} else {
		result, err = a.core.Step(src)
	}
	if err != nil {
		return err
	}
	if result.Pending != nil {
		return fmt.Errorf("the core holds the source at %d for a %s read, which no restore test makes", src.Seq, result.Pending.Kind)
	}
	a.decided = append(a.decided, src.Seq)
	for _, write := range result.Writes {
		if write.Kind != protocol.WriteCopy && write.Kind != protocol.WriteMarker {
			continue
		}
		seq, err := a.cw.Store(ctx, write, src)
		if err != nil {
			return err
		}
		a.stored = append(a.stored, storedWrite{write: write, seq: seq})
	}
	return nil
}

func (a *partitionArm) State() protocol.State { return a.core.State() }

func (a *partitionArm) Partitions() uint32 { return 1 }

func (a *partitionArm) StoreBoundary(context.Context) error { return nil }

func (a *partitionArm) BoundaryWait(time.Duration) {}

func (a *partitionArm) HeldSession(string) bool { return false }

func (a *partitionArm) OweEndPhase(_ context.Context, end store.EndPhase, unmarked []protocol.ContextKey) error {
	a.owed = append(a.owed, owedEnd{end: end, unmarked: unmarked})
	return nil
}

// owner is partition 0's owner, acquired as holder through member, and its copy writer.
func (r *restoreRig) owner(t *testing.T, member int, holder string) (*store.Owner, *store.CopyWriter) {
	t.Helper()
	owner, _, _ := r.acquire(t, member, config(0, holder))
	return owner, writerOf(t, owner, 0)
}

// arm is the arm of cw's owner with a core of state that maps the rig's cut through chain, the zero
// chain for none, reading a lane source's header block on fan-out's own connection to member 0.
func (r *restoreRig) arm(t *testing.T, cw *store.CopyWriter, chain listenerwire.RecoveryChain, state protocol.State) *partitionArm {
	t.Helper()
	core, err := protocol.New(protocol.Config{
		Partition: 0, Partitions: 1, AgentInputAfter: r.cut, Recovery: chain,
		ScopePermits: native.ScopePermits,
	}, state)
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	conn, _ := r.rig.ConnectFanout(t, 0)
	return &partitionArm{cw: cw, core: core, blocks: store.LaneBlocks{Client: &bus.Client{Conn: conn}}, records: r.records}
}

// register stores a registration record of the rig's session's context ctx under the scope person
// of the tests' project, following topics, and has a decide it.
func (r *restoreRig) register(t *testing.T, a *partitionArm, ctx string, topics ...string) {
	t.Helper()
	src := r.contextRecord(t, sid(0), ctx, registrationOf(topics...))
	r.records[src.Seq] = *src.Context
	r.process(t, a, src.Seq)
}

// process has a decide the source at seq, and store each copy and marker it owes.
func (r *restoreRig) process(t *testing.T, a *partitionArm, seq uint64) {
	t.Helper()
	if err := a.Process(testnats.Context(t), r.storedSource(t, seq)); err != nil {
		t.Fatalf("decide the source at %d and store what it owes: %v", seq, err)
	}
}

// processNew stores a source on subject as the writer, has a decide it, and returns its sequence.
func (r *restoreRig) processNew(t *testing.T, a *partitionArm, subject string) uint64 {
	t.Helper()
	seq := r.publish(t, subject, bus.Stream)
	r.process(t, a, seq)
	return seq
}

// commit has owner commit a checkpoint of the partition's last source seq, under the identities
// of both streams that cw names now, as an arm checkpoints a source every copy of which is stored.
// It covers what a production commit covers under that mailbox identity (productionCoverage).
func (r *restoreRig) commit(t *testing.T, owner *store.Owner, cw *store.CopyWriter, seq uint64) {
	t.Helper()
	mailboxes, err := cw.MailboxStreamID(testnats.Context(t))
	if err != nil {
		t.Fatalf("the writer's identity of %s: %v", native.MailboxStream, err)
	}
	checkpoint := listenerwire.FanoutCheckpoint{SourceStreamID: r.streamID(t, bus.Stream), SourceSeq: seq, MailboxStreamID: mailboxes, CoveredCopySeq: productionCoverage(owner, cw, mailboxes)}
	if err := owner.Advance(testnats.Context(t), checkpoint, nil); err != nil {
		t.Fatalf("advance to the checkpoint at %d: %v", seq, err)
	}
	if err := owner.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatalf("commit the checkpoint at %d: %v", seq, err)
	}
}

// recoverAndRebuild is the recovery of cw's owner at its activation: the recovery cw reads, and the
// rebuild from it through an arm whose core takes state as of the rebuild's start and maps the
// rig's cut through the recovery's chain. It returns the recovery and the arm.
func (r *restoreRig) recoverAndRebuild(t *testing.T, cw *store.CopyWriter, state protocol.State) (*store.Recovery, *partitionArm) {
	t.Helper()
	rec, err := cw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatalf("read the partition's recovery: %v", err)
	}
	state = state.Clone()
	state.Applied = rec.After
	a := r.arm(t, cw, rec.Chain, state)
	if err := cw.Rebuild(testnats.Context(t), rec, a); err != nil {
		t.Fatalf("rebuild from the recovery %+v: %v", rec, err)
	}
	return rec, a
}

// snapshot is a snapshot of stream, taken as the operator.
func (r *restoreRig) snapshot(t *testing.T, stream string) testnats.StreamSnapshot {
	t.Helper()
	snap, err := testnats.SnapshotStream(testnats.Context(t), r.ops.Conn(stream), stream)
	if err != nil {
		t.Fatalf("snapshot %s: %v", stream, err)
	}
	return snap
}

// restore deletes stream and restores snap in its place with JetStream's stream restore, as the
// operator, which keeps the snapshot's messages at their sequences and its configuration; then,
// before any writer resumes, writes the restore's recovery record into the restored stream's
// configuration with the identity it gives it, identity, as a restore does: test-written, in the
// shared form, naming recoveryID, the identity the snapshot held as the previous one ("" where it
// held none) and the restored stream's last sequence as restored_through. It returns the record as
// a link of the stream's chain.
func (r *restoreRig) restore(t *testing.T, stream string, snap testnats.StreamSnapshot, identity, recoveryID string) listenerwire.RecoveryLink {
	t.Helper()
	if err := r.ops.JetStream(stream).DeleteStream(testnats.Context(t), stream); err != nil {
		t.Fatalf("delete %s before its restore: %v", stream, err)
	}
	if err := testnats.RestoreStream(testnats.Context(t), r.ops.Conn(stream), stream, snap); err != nil {
		t.Fatalf("restore %s: %v", stream, err)
	}
	legacy, err := r.ops.Conn(stream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitStreamCopies(t, legacy, stream, 3)
	return r.recordRecovery(t, stream, identity, recoveryID)
}

// recordRecovery writes a restore's recovery record into stream's configuration with the identity
// it gives the stream, identity, as the operator, as a restore does: test-written, in the shared
// form, naming recoveryID, the identity the stream held as the previous one ("" where it held none)
// and the stream's last sequence as restored_through. It returns the record as a link of the
// stream's chain.
func (w *world) recordRecovery(t *testing.T, stream, identity, recoveryID string) listenerwire.RecoveryLink {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	info := s.CachedInfo()
	link := listenerwire.RecoveryLink{
		RecoveryID:      recoveryID,
		From:            info.Config.Metadata[bus.StreamIDMetadataKey],
		To:              identity,
		RestoredThrough: info.State.LastSeq,
	}
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{
		RecoveryID:       link.RecoveryID,
		PreviousStreamID: link.From,
		StreamID:         link.To,
		RestoredThrough:  link.RestoredThrough,
	})
	if err != nil {
		t.Fatalf("encode the test-written recovery record: %v", err)
	}
	cfg := info.Config
	metadata := map[string]string{}
	for key, value := range cfg.Metadata {
		metadata[key] = value
	}
	metadata[bus.StreamIDMetadataKey] = identity
	metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(record)
	cfg.Metadata = metadata
	if _, err := w.ops.JetStream(cfg.Name).UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("write the test-written recovery record into %s's configuration: %v", stream, err)
	}
	return link
}

// Content-free term markers are checked separately from the application's recovery log.
func (r *restoreRig) mailboxLog(t *testing.T, mailbox string) []string {
	t.Helper()
	var out []string
	for _, msg := range r.mailboxItems(t, mailbox) {
		header := natsgo.Header(msg.Header)
		switch marker := header.Get(native.HeaderMarker); marker {
		case "":
			out = append(out, copyAt(header.Get(native.HeaderSourceStreamID), header.Get(native.HeaderSourceSeq)))
		case native.MarkerGap:
			out = append(out, "gap "+header.Get(native.HeaderGapKind))
		default:
			out = append(out, marker)
		}
	}
	return out
}

// copyAt is mailboxLog's line of a copy of the source at seq of stream.
func copyAt(stream string, seq any) string {
	return fmt.Sprintf("copy %s:%v", stream, seq)
}

// requireLog fails the test unless mailbox's log (mailboxLog) is want.
func (r *restoreRig) requireLog(t *testing.T, mailbox string, want ...string) {
	t.Helper()
	if got := r.mailboxLog(t, mailbox); !slices.Equal(got, want) {
		t.Fatalf("%s holds\n  %q\nwant\n  %q", mailbox, got, want)
	}
}

// copyIn is the copy mailbox holds of the source at seq of stream, read at ENVOY_MAILBOXES'
// leader, failing the test unless it holds exactly one.
func (r *restoreRig) copyIn(t *testing.T, mailbox, stream string, seq uint64) *bus.SubjectMessage {
	t.Helper()
	var found []*bus.SubjectMessage
	for _, msg := range r.messagesOn(t, native.MailboxStream, mailbox) {
		header := natsgo.Header(msg.Header)
		if header.Get(native.HeaderMarker) == "" && header.Get(native.HeaderSourceStreamID) == stream &&
			header.Get(native.HeaderSourceSeq) == native.FormatSequence(seq) {
			found = append(found, &msg)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s holds %d copies of the source at %s:%d, want one", mailbox, len(found), stream, seq)
	}
	return found[0]
}

// requireMarkerID fails the test unless mailbox holds a message under envoy-fanout: and the marker
// id of m into mailbox, the id the marker's kind, stream identity and first sequence, or recovery,
// derive.
func (r *restoreRig) requireMarkerID(t *testing.T, mailbox string, m native.FanoutMarker) {
	t.Helper()
	m.MailboxSubject = mailbox
	want := native.FanoutMsgIDPrefix + markerIDOf(t, m)
	for _, msg := range r.messagesOn(t, native.MailboxStream, mailbox) {
		if natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader) == want {
			return
		}
	}
	t.Fatalf("%s holds no %s marker under %s (%+v)", mailbox, m.Kind, want, m)
}

// After a restore of ENVOY_MAILBOXES from a snapshot older than the partition's checkpoint, the
// rebuild starts at or before the source of the partition's newest copy the restored stream holds,
// never at the checkpoint, which is newer than the stream. Contexts c1 and c2 follow a topic;
// owner A copies source s1 into both and checkpoints it; ENVOY_MAILBOXES is snapshotted; A copies s2
// and s3 and checkpoints s3; the stream is restored from the snapshot under a new identity, which
// lacks the copies of s2 and s3. Owner B takes the partition over and recovers: each mailbox holds
// its registration marker and the copy of s1 the restore kept, then a stream_replaced marker naming
// the new identity, then the copies of s2 and s3, each once and with the copy id and digest it had
// before the restore, and then rebuild_complete naming the restore's recovery.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAMailboxRestoreOlderThanTheCheckpointRebuildsEveryMissingCopyThenRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw, at := fixturePointOwner(t, r)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2 := ctxN(1), ctxN(2)
	r.register(t, aArm, c1, restoreTopic)
	r.register(t, aArm, c2, restoreTopic)
	registered := aArm.decided[len(aArm.decided)-1]
	commitRecoveryPoint(t, r, a, aw, registered)
	point := requireFixturePoint(t, r, 0, at, registered, r.lastOn(t, native.MailboxStream, mailboxOf(t, sid(0), c2)))
	s1 := r.processNew(t, aArm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s1)
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.processNew(t, aArm, restoreTopic)
	s3 := r.processNew(t, aArm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s3)
	point.requireOnly(t, r, 0)
	notifications := r.streamID(t, bus.Stream)
	mailboxes := []string{mailboxOf(t, sid(0), c1), mailboxOf(t, sid(0), c2)}
	ids := map[string]string{}
	for _, mailbox := range mailboxes {
		for _, seq := range []uint64{s2, s3} {
			msg := r.copyIn(t, mailbox, notifications, seq)
			header := natsgo.Header(msg.Header)
			ids[mailbox+copyAt(notifications, seq)] = header.Get(jetstream.MsgIDHeader) + " " + header.Get(native.HeaderPublicationDigest)
		}
	}
	const restored, recovery = "mailboxes-restored", "restore-mailboxes-1"
	link := r.restore(t, native.MailboxStream, snap, restored, recovery)

	var logs logtest.Recorder
	cfg := config(0, holderB)
	cfg.Logger = slog.New(&logs)
	b, _, _ := r.acquire(t, 1, cfg)
	bw := writerOf(t, b, 0)
	rec, _ := r.recoverAndRebuild(t, bw, aArm.State())
	if rec.After.StreamID != notifications || rec.After.Seq >= s1 {
		t.Fatalf("the rebuild starts after %+v, want at or before %s:%d, the source of the newest copy the restored stream holds", rec.After, notifications, s1)
	}
	point.requireRecovery(t, rec, &logs, link.RestoredThrough)
	for _, mailbox := range mailboxes {
		r.requireLog(t, mailbox,
			native.MarkerRegistration, copyAt(notifications, s1),
			"gap "+native.GapKindStreamReplaced,
			copyAt(notifications, s2), copyAt(notifications, s3),
			native.MarkerRegistration, native.MarkerRebuildComplete)
		for _, seq := range []uint64{s2, s3} {
			msg := r.copyIn(t, mailbox, notifications, seq)
			header := natsgo.Header(msg.Header)
			if got := header.Get(jetstream.MsgIDHeader) + " " + header.Get(native.HeaderPublicationDigest); got != ids[mailbox+copyAt(notifications, seq)] {
				t.Fatalf("the rebuilt copy of %d in %s carries %q, want the copy id and digest before the restore, %q", seq, mailbox, got, ids[mailbox+copyAt(notifications, seq)])
			}
			requireHeader(t, "the rebuilt copy", msg, native.HeaderMailboxStreamID, restored)
		}
		r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: restored, GapFirstSeq: link.RestoredThrough + 1})
		r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.MarkerRebuildComplete, RecoveryID: recovery})
	}
}

// After a restore of ENVOY_NOTIFICATIONS, the rebuild starts at the checkpoint mapped through the
// chain of recovery records: the restored identity at the lower of the checkpoint's sequence and
// restored_through. Context c1 follows a topic; owner A copies s1 and checkpoints it; s2 and s3 are
// stored and not yet decided; the stream is snapshotted; s4 is stored, and lost with the restore,
// which gives the stream a new identity and keeps s1 to s3. A new source n1 takes s4's sequence.
// Owner B recovers: the rebuild starts after s1 under the new identity and runs to the stream's
// tail, so c1's mailbox holds the copy of s1, a stream_replaced marker naming the new identity at
// the first sequence the restore lost, the copies of s2, s3 and n1, and then rebuild_complete. The
// copies of s2 and s3, which the old identity stored first, carry the digests of positions under
// that identity; n1's, of its position under the new one, so it is not taken for s4's.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestASourceStreamRestoreRebuildsFromTheMappedPosition(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	s3 := r.publish(t, restoreTopic, bus.Stream)
	snap := r.snapshot(t, bus.Stream)
	s4 := r.publish(t, restoreTopic, bus.Stream)
	old := r.streamID(t, bus.Stream)
	const restored = "notifications-restored"
	link := r.restore(t, bus.Stream, snap, restored, "restore-notifications-1")
	if link.RestoredThrough != s3 {
		t.Fatalf("the restored stream's last sequence is %d, want s3's, %d", link.RestoredThrough, s3)
	}
	n1 := r.publish(t, restoreTopic, bus.Stream)
	if n1 != s4 {
		t.Fatalf("the new source is at %d, want the sequence the restore lost, %d", n1, s4)
	}

	_, bw := r.owner(t, 1, holderB)
	rec, _ := r.recoverAndRebuild(t, bw, aArm.State())
	if want := (protocol.Position{StreamID: restored, Seq: s1}); rec.After != want {
		t.Fatalf("the rebuild starts after %+v, want the checkpoint mapped through the chain, %+v", rec.After, want)
	}
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(old, s1),
		"gap "+native.GapKindStreamReplaced,
		copyAt(restored, s2), copyAt(restored, s3), copyAt(restored, n1),
		native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: restored, GapFirstSeq: s3 + 1})
	for _, seq := range []uint64{s2, s3} {
		want := digestOf(t, "", native.PositionPublicationID(old, seq), restoreTopic)
		requireHeader(t, "the copy of the retained source", r.copyIn(t, mailbox, restored, seq), native.HeaderPublicationDigest, want.String())
	}
	want := digestOf(t, "", native.PositionPublicationID(restored, n1), restoreTopic)
	requireHeader(t, "the copy of the new source", r.copyIn(t, mailbox, restored, n1), native.HeaderPublicationDigest, want.String())
}

// After a restore of envoy_fanout, the rebuild starts at the restored checkpoint. Contexts c1 and
// c2 follow a topic; owner A copies s1 and checkpoints it; envoy_fanout is snapshotted; A copies s2
// and s3 and checkpoints s3; envoy_fanout is restored from the snapshot, so the partition's
// checkpoint is s1's again. Owner B recovers with the state the restored checkpoint was written
// with, as its arm recovers it from the restored context keys: its rebuild runs from the restored
// checkpoint to the stream's tail and decides s2 and s3 again, whose copies ENVOY_MAILBOXES still
// holds, so each mailbox holds each copy once, then rebuild_complete naming the restore's recovery,
// then the copy of a later source.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAnEnvoyFanoutRestoreRebuildsFromTheRestoredCheckpoint(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2 := ctxN(1), ctxN(2)
	r.register(t, aArm, c1, restoreTopic)
	r.register(t, aArm, c2, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	atCheckpoint := aArm.State()
	snap := r.snapshot(t, stateStream)
	s2 := r.processNew(t, aArm, restoreTopic)
	s3 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s3)
	const recovery = "restore-state-1"
	r.restore(t, stateStream, snap, "fanout-state-restored", recovery)
	if got, ok := r.world.checkpoint(t, 0); !ok || got.SourceSeq != s1 {
		t.Fatalf("the restored checkpoint is %+v (present %t), want s1's, %d", got, ok, s1)
	}
	notifications := r.streamID(t, bus.Stream)

	_, bw := r.owner(t, 1, holderB)
	rec, bArm := r.recoverAndRebuild(t, bw, atCheckpoint)
	if want := (protocol.Position{StreamID: notifications, Seq: s1}); rec.After != want {
		t.Fatalf("the rebuild starts after %+v, want the restored checkpoint, %+v", rec.After, want)
	}
	if rec.Through < s3 || len(bArm.decided) < 2 || bArm.decided[0] != s2 || bArm.decided[1] != s3 {
		t.Fatalf("the rebuild ends at %d and handed the arm the sources at %v, want it to run past s3, at %d, from s2 on", rec.Through, bArm.decided, s3)
	}
	s4 := r.processNew(t, bArm, restoreTopic)
	for _, ctx := range []string{c1, c2} {
		mailbox := mailboxOf(t, sid(0), ctx)
		r.requireLog(t, mailbox,
			native.MarkerRegistration,
			copyAt(notifications, s1), copyAt(notifications, s2), copyAt(notifications, s3),
			native.MarkerRegistration, native.MarkerRebuildComplete,
			copyAt(notifications, s4))
		r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.MarkerRebuildComplete, RecoveryID: recovery})
	}
}

// holderD is a fourth replica, which contends for a partition after the other three owned it.
const holderD = "replica-d"

// A restore of envoy_fanout to before a takeover takes the owner key back below the terms the
// fences' versions name, and a contender still acquires both fences, at a term above every one of
// them, while every former owner stays refused. Owner A acquires the partition at term 1;
// envoy_fanout is snapshotted; B and then C take it over, at terms 2 and 3, and C's term stands in
// both fences; envoy_fanout is restored from the snapshot, so its owner key names A, active at term
// 1, at A's revision again. Contender D acquires in every step at its first attempt: at term 4, the
// owner key active at D's fence sequences, and the mailbox fence holding D's version beside C's,
// which D's cleanup deletes after its first copy (store.Owner.CleanUpFence). A copy and a
// control record under each former owner's fence are refused, and A's state batch, whose owner
// revision the restore made current again, is refused once D holds the key; D's copy, control
// record and state batch are stored. The writer hold of the restore stops a former owner whose
// revision the restored stream's reused sequences may reach, so B and C write no state batch here.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAContenderAfterAnEnvoyFanoutRestoreTakesATermAboveEveryFence(t *testing.T) {
	r := startRestoreRig(t)
	const p = 0
	a, aJS, _ := r.acquire(t, 0, config(p, holderA))
	snap := r.snapshot(t, stateStream)
	b, bJS, _ := r.acquire(t, 1, config(p, holderB))
	c, cJS, _ := r.acquire(t, 2, config(p, holderC))
	if b.Term() != 2 || c.Term() != 3 {
		t.Fatalf("B and C hold terms %d and %d, want 2 and 3", b.Term(), c.Term())
	}
	r.requireVersions(t, bus.Stream, native.CopyFenceSubject(p), 1, 2, 3)
	r.requireVersions(t, native.MailboxStream, native.MailboxFenceSubject(p), 2, 3)
	r.restore(t, stateStream, snap, "fanout-state-restored", "restore-state-1")
	r.requireOwner(t, p, 1, holderA, listenerwire.FanoutPhaseActive, a)

	d, dJS, _ := r.acquire(t, 0, config(p, holderD))
	if d.Term() != 4 {
		t.Fatalf("D acquires at term %d, want 4, above the term 3 both fences' versions name", d.Term())
	}
	r.requireOwner(t, p, 4, holderD, listenerwire.FanoutPhaseActive, d)
	r.requireVersions(t, bus.Stream, native.CopyFenceSubject(p), 1, 2, 3, 4)
	r.requireVersions(t, native.MailboxStream, native.MailboxFenceSubject(p), 3, 4)

	for _, former := range []struct {
		name  string
		owner *store.Owner
		js    jetstream.JetStream
	}{{"A", a, aJS}, {"B", b, bJS}, {"C", c, cJS}} {
		_, err := r.copyUnder(t, former.js, p, r.source(t, p), former.owner.MailboxFence().Seq)
		requireRefusedByFence(t, former.name+"'s copy after D acquired", err)
		_, err = controlUnder(t, former.js, p, native.AuthorityPassSubject, former.owner.CopyFence().Seq)
		requireRefusedByFence(t, former.name+"'s control record after D acquired", err)
	}
	src := r.source(t, p)
	if err := a.Advance(testnats.Context(t), r.checkpointAt(t, a, nil, src), nil); err != nil {
		t.Fatalf("A's progress through %d: %v", src, err)
	}
	requireStop(t, "A's state batch after D acquired", a.Checkpoint(testnats.Context(t)), store.ErrStateWriteRefused)

	if _, err := r.copyUnder(t, dJS, p, src, d.MailboxFence().Seq); err != nil {
		t.Fatalf("D's copy under its mailbox fence: %v", err)
	}
	if _, err := controlUnder(t, dJS, p, native.AuthorityPassSubject, d.CopyFence().Seq); err != nil {
		t.Fatalf("D's control record under its copy fence: %v", err)
	}
	r.commit(t, d, writerOf(t, d, 0), src)
	if checkpoint, ok := r.checkpoint(t, p); !ok || checkpoint.SourceSeq != src {
		t.Fatalf("partition %d's checkpoint is %+v (present %t), want D's at %d", p, checkpoint, ok, src)
	}
}

// A source with no Nats-Msg-Id keeps its position publication id across a restore, so its rebuilt
// copy is the copy written before (fanout-v-ids case 4). Context c1 of session B takes B's direct
// mail; ENVOY_MAILBOXES is snapshotted; a source of direct mail to B with no Nats-Msg-Id is stored,
// owner A copies it and checkpoints it; ENVOY_NOTIFICATIONS is snapshotted, holding the source. One
// restore restores ENVOY_NOTIFICATIONS from its snapshot and ENVOY_MAILBOXES from the earlier one,
// which lacks the copy, each under a new identity. Owner B recovers: the copy it rebuilds carries
// the digest and the copy id of the copy written before the restore, those of the source's
// position under the identity that first stored it, not under the restored stream's identity.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestARebuiltCopyOfAnIdlessSourceKeepsItsDigestAndCopyIdAcrossARestore(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1)
	mailboxSnap := r.snapshot(t, native.MailboxStream)
	const sender = "ses_stated_sender"
	subject := contracts.AgentSubject(project, sid(0))
	s := r.publishMsg(t, &natsgo.Msg{Subject: subject, Data: envelope(sender)})
	r.process(t, aArm, s)
	commitRecoveryPoint(t, r, a, aw, s)
	old := r.streamID(t, bus.Stream)
	before := r.copyIn(t, mailbox, old, s)
	wantDigest := digestOf(t, sender, native.PositionPublicationID(old, s), subject)
	wantID := native.FanoutMsgIDPrefix + copyIDOf(t, wantDigest, mailbox)
	requireHeader(t, "the copy before the restore", before, native.HeaderPublicationDigest, wantDigest.String())
	requireHeader(t, "the copy before the restore", before, jetstream.MsgIDHeader, wantID)
	notificationsSnap := r.snapshot(t, bus.Stream)
	const restored, recovery = "notifications-restored", "restore-both-1"
	r.restore(t, bus.Stream, notificationsSnap, restored, recovery)
	r.restore(t, native.MailboxStream, mailboxSnap, "mailboxes-restored", recovery)
	if got := r.mailboxItems(t, mailbox); len(got) != 1 {
		t.Fatalf("the restored %s holds %d messages, want the registration marker alone", mailbox, len(got))
	}

	_, bw := r.owner(t, 1, holderB)
	rec, _ := r.recoverAndRebuild(t, bw, aArm.State())
	if want := (protocol.Position{StreamID: restored}); rec.After != want {
		t.Fatalf("the rebuild starts after %+v, want %+v: no recovery point covers only what the restored %s holds", rec.After, want, native.MailboxStream)
	}
	rebuilt := r.copyIn(t, mailbox, restored, s)
	requireHeader(t, "the rebuilt copy", rebuilt, native.HeaderPublicationDigest, wantDigest.String())
	requireHeader(t, "the rebuilt copy", rebuilt, jetstream.MsgIDHeader, wantID)
	r.requireLog(t, mailbox,
		native.MarkerRegistration,
		"gap "+native.GapKindStreamReplaced, "gap "+native.GapKindStreamReplaced,
		native.MarkerRegistration, copyAt(restored, s),
		native.MarkerRegistration, native.MarkerRebuildComplete)
}

// A lane message that its writer repeats after a restore carries one Envoy-Publication-Digest at
// both deliveries, the one the copy writer makes from its Nats-Msg-Id, so the host's
// handled-publication record drops the repeat; a second message of the same writer to the same
// session, with the same body and an id of its own, carries another (fanout-v-eligibility).
// Context c1 of the rig's session takes project-less mail, and owner A checkpoints its
// registration; ENVOY_NOTIFICATIONS and ENVOY_MAILBOXES are each backed up; the broker's wake w1 is
// stored on the session's wake subject as the broker writes it, and owner A copies it and
// checkpoints it. Both streams are restored from the backups, each under a new identity, so neither
// holds w1 or its copy; one other message is stored on ENVOY_NOTIFICATIONS; the writer repeats w1
// under its Nats-Msg-Id, and the repeat is stored at another sequence than w1. Owner B recovers and
// copies the repeat, and its copy carries the digest of w1's first copy. Then the wake w2, with
// w1's body and its own id, is stored and B copies it, with a digest of its own. Each digest is the
// one of its wake's Nats-Msg-Id.
//
// The backups are taken before w1 is stored: a restore from a backup that held w1 would keep w1 at
// its own sequence. The other message takes that sequence, so the repeat lands at another, and a
// digest made from the stream position in place of the id (controls/lane-digest-from-position.patch)
// would differ between the two deliveries. Owner A checkpoints c1's registration before the backups
// so its recovery point covers only writes the backups hold: w1's checkpoint covers w1's copy,
// which they lack, so without that point the rebuild would start before the registration and store
// its marker again.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestALaneMessageDeliveredTwiceCarriesOneDigest(t *testing.T) {
	const wakeBody = `{"source":"envoy","payload":""}`
	r := startRestoreRig(t)
	subject, err := native.BrokerWakeSubject(sid(0))
	if err != nil {
		t.Fatal(err)
	}
	storeWake := func(msgID string) uint64 {
		t.Helper()
		return r.publishMsg(t, &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: {msgID}}, Data: []byte(wakeBody)})
	}

	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1)
	r.commit(t, a, aw, aArm.State().Applied.Seq)
	notificationsBackup := r.snapshot(t, bus.Stream)
	mailboxesBackup := r.snapshot(t, native.MailboxStream)
	firstID := "brokerwake." + id.New()
	w1 := storeWake(firstID)
	r.process(t, aArm, w1)
	r.commit(t, a, aw, w1)
	old := r.streamID(t, bus.Stream)
	first := natsgo.Header(r.copyIn(t, mailbox, old, w1).Header).Get(native.HeaderPublicationDigest)
	const restored, recovery = "notifications-restored", "restore-both-1"
	r.restore(t, bus.Stream, notificationsBackup, restored, recovery)
	r.restore(t, native.MailboxStream, mailboxesBackup, "mailboxes-restored", recovery)
	r.publish(t, restoreTopic, bus.Stream)
	repeat := storeWake(firstID)
	if repeat == w1 {
		t.Fatalf("the writer's repeat of the wake under %s is stored at %d, the original's sequence; want another", firstID, repeat)
	}

	_, bw := r.owner(t, 1, holderB)
	_, bArm := r.recoverAndRebuild(t, bw, aArm.State())
	r.requireLog(t, mailbox,
		native.MarkerRegistration,
		"gap "+native.GapKindStreamReplaced, "gap "+native.GapKindStreamReplaced,
		copyAt(restored, repeat),
		native.MarkerRegistration, native.MarkerRebuildComplete)
	if again := natsgo.Header(r.copyIn(t, mailbox, restored, repeat).Header).Get(native.HeaderPublicationDigest); again != first {
		t.Fatalf("the copy of the writer's repeat at %d carries the digest %s, and the wake's first copy, of %d, carries %s; want one digest", repeat, again, w1, first)
	}

	secondID := "brokerwake." + id.New()
	w2 := storeWake(secondID)
	src := r.storedSource(t, w2)
	if src.HeaderBlock, err = bArm.blocks.ReadLaneBlock(testnats.Context(t), w2); err != nil {
		t.Fatalf("read again the header block of the wake at %d: %v", w2, err)
	}
	writes := mailboxWrites(t, bArm.core, src)
	if len(writes) != 1 || writes[0].Mailbox != mailbox {
		t.Fatalf("the core owes %+v for the wake at %d, want its copy into c1 alone", writes, w2)
	}
	seq := storeOne(t, bw, writes[0], src)
	second := r.messageAt(t, native.MailboxStream, seq)
	if got := natsgo.Header(second.Header).Get(native.HeaderPublicationDigest); got == first {
		t.Fatalf("the copy the writer stored for the distinct wake at %d, at %d, carries the first wake's digest %s, want one of its own", w2, seq, first)
	}
	requireHeader(t, "the distinct wake's copy", second, native.HeaderSourceSeq, native.FormatSequence(w2))
	if want := digestOf(t, "", native.MsgIDPublicationID(firstID), subject); first != want.String() {
		t.Fatalf("the wake at %d carries the digest %s, want %s, its Nats-Msg-Id's", w1, first, want)
	}
	requireHeader(t, "the distinct wake's copy", second, native.HeaderPublicationDigest, digestOf(t, "", native.MsgIDPublicationID(secondID), subject).String())
}

// A live owner that reads a restore after a writer hold rebuilds in place, under its own term,
// through the stream's tail, and a stream_replaced marker is stored in each registered mailbox
// before any later copy. Contexts c1 and c2 follow a topic; owner A, on a storage connection that
// reconnects, copies s1 and checkpoints it; ENVOY_MAILBOXES is restored from a snapshot taken then,
// which holds A's own mailbox fence, under a new identity, while A's connection is held. A's next
// copy is refused until it recovers and A does not stop; both fences still hold A's versions, so A
// recovers in place: its rebuild runs past s1, the source it had reached, through the stream's
// tail, so s2 is copied before rebuild_complete, and s3 is copied after it as any source is. In
// each mailbox the first message above the restored stream's tail is the stream_replaced marker
// naming the new identity.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestALiveOwnerRebuildsInPlaceThroughTheStreamsTailAfterARestore(t *testing.T) {
	r := startRestoreRig(t)
	a, aConn, aProxy := r.acquireReconnecting(t, 0, config(0, holderA))
	aw := writerOf(t, a, 0)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2 := ctxN(1), ctxN(2)
	r.register(t, aArm, c1, restoreTopic)
	r.register(t, aArm, c2, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	atCheckpoint := aArm.State()
	snap := r.snapshot(t, native.MailboxStream)
	const restored = "mailboxes-restored"
	link := r.restore(t, native.MailboxStream, snap, restored, "restore-mailboxes-1")
	holdWriter(t, aConn, aProxy)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	if err := aArm.Process(testnats.Context(t), r.storedSource(t, s2)); !errors.Is(err, store.ErrRecoverInPlace) {
		t.Fatalf("A's copy after the restore it read after a writer hold: %v, want it refused until A recovers in place", err)
	}
	if err := a.Err(); err != nil {
		t.Fatalf("A stopped at a restore both of its fences survived: %v", err)
	}
	if found, err := aw.Restored(testnats.Context(t)); err != nil || !found {
		t.Fatalf("A's writer reports a restore since its last read: %t, %v; want one", found, err)
	}
	notifications := r.streamID(t, bus.Stream)
	rec, err := aw.RecoverInPlace(testnats.Context(t), protocol.Position{StreamID: notifications, Seq: s1})
	if err != nil {
		t.Fatalf("A's recovery in place: %v", err)
	}
	if rec.After.Seq > s1 {
		t.Fatalf("A's rebuild in place starts after %d, want at or before s1, at %d", rec.After.Seq, s1)
	}
	state := atCheckpoint.Clone()
	state.Applied = rec.After
	rebuilt := r.arm(t, aw, rec.Chain, state)
	if err := aw.Rebuild(testnats.Context(t), rec, rebuilt); err != nil {
		t.Fatalf("A's rebuild in place: %v", err)
	}
	if rec.Through < s2 {
		t.Fatalf("A's rebuild in place ends at %d, want at or past s2, at %d, stored before the recovery", rec.Through, s2)
	}
	s3 := r.processNew(t, rebuilt, restoreTopic)
	if err := a.Err(); err != nil {
		t.Fatalf("A stopped after its rebuild in place: %v", err)
	}
	for _, ctx := range []string{c1, c2} {
		mailbox := mailboxOf(t, sid(0), ctx)
		r.requireLog(t, mailbox,
			native.MarkerRegistration, copyAt(notifications, s1),
			"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2), native.MarkerRegistration, native.MarkerRebuildComplete,
			copyAt(notifications, s3))
		var above []*bus.SubjectMessage
		for _, msg := range r.messagesOn(t, native.MailboxStream, mailbox) {
			if msg.Sequence > link.RestoredThrough {
				above = append(above, &msg)
			}
		}
		if len(above) < 2 {
			t.Fatalf("the restored mailbox %s holds %d new messages, want its term marker before its gap marker", mailbox, len(above))
		}
		pred, ok := native.ParseMailboxPredecessor(natsgo.Header(above[0].Header).Get(native.HeaderMailboxPredecessor))
		if !ok || pred.Seq == 0 || pred.Seq > link.RestoredThrough {
			t.Fatalf("the restored term marker names %+v, want a predecessor in the restored history through %d", pred, link.RestoredThrough)
		}
		requireTermMarker(t, *above[0], mailbox, pred.Seq)
		if natsgo.Header(above[1].Header).Get(native.HeaderGapKind) != native.GapKindStreamReplaced {
			t.Fatalf("the message after %s's restored term marker is not the stream_replaced marker", mailbox)
		}
		requireHeader(t, "the stream_replaced marker", above[1], native.HeaderMailboxStreamID, restored)
		r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: restored, GapFirstSeq: link.RestoredThrough + 1})
	}
}

// The writer hold of a store account ends every connection fan-out holds in its serving account,
// so fan-out writes nothing under the state it held before a restore under the hold. Owner A, on a
// storage connection that reconnects, copies s1 and checkpoints it, and fan-out holds a second
// connection that reconnects; ENVOY_MAILBOXES is snapshotted; the hold ends every connection of
// every declared account but the operators', and ENVOY_MAILBOXES is restored from the snapshot
// under a new identity before fan-out writes again. The hold ended each of fan-out's connections,
// which each reconnected, and A's next copy is refused until it recovers in place
// (store.ErrRecoverInPlace), so no copy of s2 lands in the restored stream. The test's log names
// the hold it ran.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestTheWriterHoldEndsEveryConnectionFanoutHolds(t *testing.T) {
	r := startRestoreRig(t)
	t.Log("writer hold: fanouttest.Rig.HoldWriters, the stand-in that ends every connection of every declared account but the operators'; the writer hold's own operation needs the auth callout, which the rig does not run")
	a, aConn, _ := r.acquireReconnecting(t, 0, config(0, holderA))
	other, _ := r.rig.ConnectFanout(t, 1, reconnecting()...)
	aw := writerOf(t, a, 0)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	snap := r.snapshot(t, native.MailboxStream)

	type held struct {
		conn               *natsgo.Conn
		member             int
		cid, reconnections uint64
	}
	var fanout []held
	for _, conn := range []*natsgo.Conn{aConn, other} {
		cid, err := conn.GetClientID()
		if err != nil {
			t.Fatalf("the server's id of fan-out's connection: %v", err)
		}
		fanout = append(fanout, held{conn: conn, member: r.rig.Member(conn.ConnectedServerName()), cid: cid, reconnections: conn.Stats().Reconnects})
	}
	ended := r.rig.HoldWriters(t)
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")
	for _, h := range fanout {
		if !slices.Contains(ended[h.member], h.cid) {
			t.Fatalf("the writer hold left fan-out's connection %d on %s open; it ended %v", h.cid, r.rig.Name(h.member), ended)
		}
		testwait.Until(t, "fan-out's connection to reconnect after the hold", func() (uint64, bool) {
			reconnections := h.conn.Stats().Reconnects
			return reconnections, reconnections > h.reconnections && h.conn.IsConnected()
		})
	}

	ack, err := r.ops.JetStream(bus.Stream).Publish(testnats.Context(t), restoreTopic, []byte(`{"test":"after the hold"}`))
	if err != nil {
		t.Fatalf("store a source after the hold: %v", err)
	}
	if err := aArm.Process(testnats.Context(t), r.storedSource(t, ack.Sequence)); !errors.Is(err, store.ErrRecoverInPlace) {
		t.Fatalf("A's copy of %d after the hold and the restore under it: %v, want it refused until A recovers in place", ack.Sequence, err)
	}
	r.requireLog(t, mailboxOf(t, sid(0), c1), native.MarkerRegistration, copyAt(r.streamID(t, bus.Stream), s1))
}

// A former holder that reads a restore after a writer hold stops, and writes nothing, where a
// fence no longer holds its version, even where the restore put its mailbox fence back. Owner A
// copies s1 and checkpoints it; ENVOY_MAILBOXES is snapshotted, holding A's mailbox fence; B takes
// the partition over, which replaces both fences; ENVOY_MAILBOXES is restored from the snapshot, so
// its fence holds A's version again and would take A's writes. A, held meanwhile, reads the
// restore: its recovery in place reads the copy fence, which holds B's version, and stops A. The
// mailbox holds nothing of A's above the restored tail.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAPausedFormerHolderStopsAtARestoreThatPutsItsMailboxFenceBack(t *testing.T) {
	r := startRestoreRig(t)
	a, aConn, aProxy := r.acquireReconnecting(t, 0, config(0, holderA))
	aw := writerOf(t, a, 0)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	atCheckpoint := aArm.State()
	snap := r.snapshot(t, native.MailboxStream)
	stateSnap := r.snapshot(t, stateStream)
	r.acquire(t, 1, config(0, holderB))
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")
	r.restore(t, stateStream, stateSnap, "fanout-state-restored", "restore-state-1")
	holdWriter(t, aConn, aProxy)
	if found, err := aw.Restored(testnats.Context(t)); err != nil || !found {
		t.Fatalf("A's writer reports a restore since its last read: %t, %v; want one", found, err)
	}
	notifications := r.streamID(t, bus.Stream)
	rec, err := aw.RecoverInPlace(testnats.Context(t), protocol.Position{StreamID: notifications, Seq: s1})
	if err == nil {
		state := atCheckpoint.Clone()
		state.Applied = rec.After
		err = aw.Rebuild(testnats.Context(t), rec, r.arm(t, aw, rec.Chain, state))
	}
	r.requireLog(t, mailbox, native.MarkerRegistration, copyAt(notifications, s1))
	if !errors.Is(err, store.ErrRestored) {
		t.Fatalf("the former holder's recovery in place: %v, want its stop for the restore", err)
	}
	requireStop(t, "A after the restore", a.Err(), store.ErrRestored)
}

// A live owner that reads a restore after a writer hold stops, and writes nothing, where the
// restore took the owner key back to a snapshot from before its activation, though both fences
// still hold its versions: the owner revision is a fence of its own. Owner A copies s1 and
// checkpoints it; envoy_fanout is snapshotted, its owner key A's; B, on a storage connection that
// reconnects, takes the partition over, copies s2 and checkpoints it; envoy_fanout is restored
// from the snapshot while B's connection is held, so its owner key is A's again. B's recovery in
// place stops B (store.ErrRestored) before any rebuild marker or copy, and the mailbox holds
// nothing above s2's copy. Contender C then acquires at term 3, above the term 2 that both fences'
// versions name.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestALiveOwnerStopsAtARestoreThatTakesItsOwnerKeyBack(t *testing.T) {
	r := startRestoreRig(t)
	a, _, _ := r.acquire(t, 0, config(0, holderA))
	aw := writerOf(t, a, 0)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	snap := r.snapshot(t, stateStream)

	b, bConn, bProxy := r.acquireReconnecting(t, 1, config(0, holderB))
	bw := writerOf(t, b, 0)
	bArm := r.arm(t, bw, listenerwire.RecoveryChain{}, aArm.State())
	s2 := r.processNew(t, bArm, restoreTopic)
	r.commit(t, b, bw, s2)
	r.restore(t, stateStream, snap, "fanout-state-restored", "restore-state-1")
	r.requireOwner(t, 0, 1, holderA, listenerwire.FanoutPhaseActive, a)
	holdWriter(t, bConn, bProxy)
	if found, err := bw.Restored(testnats.Context(t)); err != nil || !found {
		t.Fatalf("B's writer reports a restore since its last read: %t, %v; want one", found, err)
	}
	notifications := r.streamID(t, bus.Stream)
	rec, err := bw.RecoverInPlace(testnats.Context(t), protocol.Position{StreamID: notifications, Seq: s2})
	if err == nil {
		state := bArm.State().Clone()
		state.Applied = rec.After
		err = bw.Rebuild(testnats.Context(t), rec, r.arm(t, bw, rec.Chain, state))
	}
	r.requireLog(t, mailbox, native.MarkerRegistration, copyAt(notifications, s1), copyAt(notifications, s2))
	if !errors.Is(err, store.ErrRestored) {
		t.Fatalf("B's recovery in place after its owner key was taken back: %v, want its stop for the restore", err)
	}
	requireStop(t, "B after the restore", b.Err(), store.ErrRestored)

	c, _, _ := r.acquire(t, 2, config(0, holderC))
	if c.Term() != 3 {
		t.Fatalf("C acquires at term %d, want 3, above the term 2 that both fences' versions name", c.Term())
	}
}

// A commit while a live owner's rebuild in place runs moves the partition's checkpoint to the
// source the owner had reached when it recovered in place, never behind the one it committed, and
// names the identities before the restore, so the restore stays owed until the rebuild ends.
// Partition 1's routed owner, on a storage connection that reconnects, applies a registration,
// copies s1 and commits it with a recovery point; ENVOY_MAILBOXES is snapshotted; the owner copies
// s2 and commits it, then copies s3. The stream is restored from the snapshot under a new identity
// while the owner's connection is held, and the owner recovers in place: its rebuild starts after
// s1, at that point, whose copy the restored stream holds, below its checkpoint. A commit step
// before the rebuild's first step moves the checkpoint to s3 under the old mailbox identity, and
// the router's commit step then moves nothing. Then either the owner goes on, and once its rebuild
// has ended a commit names the restored identity and the restore's recovery; or it stops there,
// and the owner that takes the partition over recovers from that checkpoint, still owes the
// restore, and rebuilds the copies of s2 and s3 the restore lost. In the last row the owner
// rebuilds s2 before those commit steps, which store s2 as the open rebuild's progress under the
// checkpoint at s3, and it stops there: the owner that takes the partition over resumes after s2,
// not after s3, and rebuilds s3's copy. Each mailbox ends holding every copy once.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestACommitDuringARebuildInPlaceKeepsTheRestoreOwed(t *testing.T) {
	for _, row := range []struct {
		name    string
		restart bool
		rebuilt bool
	}{
		{name: "the owner goes on"},
		{name: "the owner stops mid-rebuild", restart: true},
		{name: "the owner stops after it rebuilt s2", restart: true, rebuilt: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			clock := fixturePointClock(t)
			var logs logtest.Recorder
			o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
				cfg.Clock, cfg.Logger = clock, slog.New(&logs)
				return cfg
			}, reconnecting()...)
			ctx := testnats.Context(t)
			o.decideThrough(t, o.c.Register(restoreTopic))
			mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
			s1 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s1)
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatalf("commit through s1: %v", err)
			}
			notifications := r.streamID(t, bus.Stream)
			point := awaitFixturePoint(t, r, clock, s1, r.copyIn(t, mailbox, notifications, s1).Sequence)
			snap := r.snapshot(t, native.MailboxStream)
			s2 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s2)
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatalf("commit through s2: %v", err)
			}
			s3 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s3)
			before, ok := r.checkpoint(t, 1)
			if !ok || before.SourceSeq != s2 {
				t.Fatalf("partition 1's checkpoint is %+v (present %t), want s2's, %d", before, ok, s2)
			}
			const restored, recovery = "mailboxes-restored", "restore-mailboxes-1"
			link := r.restore(t, native.MailboxStream, snap, restored, recovery)
			r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
			if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
				t.Fatalf("the owner's recovery in place after the restore: began %t, %v; want a rebuild", began, err)
			}
			point.requireSelected(t, &logs, protocol.Position{StreamID: notifications, Seq: s1}, link.RestoredThrough)
			if row.rebuilt {
				for o.owner.Seen() < s2 {
					if _, err := o.owner.RebuildStep(ctx); err != nil && !errors.Is(err, store.ErrUndecided) {
						t.Fatalf("a step of the rebuild in place: %v", err)
					}
				}
			}
			requireOwed := func(what string) {
				t.Helper()
				got, ok := r.checkpoint(t, 1)
				if !ok || got.SourceStreamID != before.SourceStreamID || got.SourceSeq != s3 || got.MailboxStreamID != before.MailboxStreamID || got.RecoveryID != "" {
					t.Fatalf("after %s during the rebuild in place, partition 1's checkpoint is %+v (present %t); want s3's, %d, under the identities before the restore, %s and %s, with no restore passed", what, got, ok, s3, before.SourceStreamID, before.MailboxStreamID)
				}
			}
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatalf("a commit step during the rebuild in place: %v", err)
			}
			requireOwed("a commit step")
			if err := o.owner.CommitThrough(ctx, s3+1); err != nil {
				t.Fatalf("the router's commit step during the rebuild in place: %v", err)
			}
			requireOwed("the router's commit step")
			if got, _ := r.checkpoint(t, 1); row.rebuilt && (got.OpenRebuild == nil || got.OpenRebuild.Progress == nil || *got.OpenRebuild.Progress != s2) {
				t.Fatalf("after the rebuild in place rebuilt s2, partition 1's open rebuild is %+v, want s2, %d, as its progress", got.OpenRebuild, s2)
			}

			if row.restart {
				o.owner.Close()
				conn, proxy := r.rig.ConnectFanout(t, 1)
				b, err := activateRouted(ctx, conn, routedConfig(holderB, r.rig.KeepPinned(t, proxy.URL())), 1)
				if err != nil {
					t.Fatalf("activate partition 1 as %s after the owner stopped mid-rebuild: %v", holderB, err)
				}
				t.Cleanup(b.Close)
			} else {
				for done := false; !done; {
					var err error
					if done, err = o.owner.RebuildStep(ctx); err != nil && !errors.Is(err, store.ErrUndecided) {
						t.Fatalf("a step of the rebuild in place: %v", err)
					}
				}
				if err := o.owner.CommitStep(ctx); err != nil {
					t.Fatalf("the commit after the rebuild in place: %v", err)
				}
			}
			if got, ok := r.checkpoint(t, 1); !ok || got.SourceSeq < s3 || got.MailboxStreamID != restored || got.RecoveryID != recovery {
				t.Fatalf("once the rebuild has ended, partition 1's checkpoint is %+v (present %t), want one at or past s3, %d, under %s and recovery %s", got, ok, s3, restored, recovery)
			}
			r.requireLog(t, mailbox,
				native.MarkerRegistration, copyAt(notifications, s1),
				"gap "+native.GapKindStreamReplaced,
				copyAt(notifications, s2), copyAt(notifications, s3), native.MarkerRegistration, native.MarkerRebuildComplete)
		})
	}
}

func TestAnAutomaticRebuildInPlaceCommitsItsSettledCheckpoint(t *testing.T) {
	testAutomaticRebuildInPlaceClose(t, false)
}

func TestAnAutomaticRebuildInPlaceRetriesItsRefusedClosingCheckpoint(t *testing.T) {
	testAutomaticRebuildInPlaceClose(t, true)
}

func testAutomaticRebuildInPlaceClose(t *testing.T, refuseClose bool) {
	t.Helper()
	r := startRestoreRig(t)
	at := &pointClock{at: time.Now().UTC()}
	configure := func(cfg scan.Config) scan.Config {
		cfg.Clock, cfg.CheckpointEvery, cfg.Batch = at.clock(), time.Hour, 10000
		return cfg
	}
	o := confirmingOwnerOf(t, r.world, configure, reconnecting()...)
	ctx := testnats.Context(t)
	own := o.c.Register(restoreTopic)
	o.decideThrough(t, own)
	t.Logf("O's registration's cut lies at %d", own)
	first := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, first)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit the kept source at %d: %v", first, err)
	}
	snap := r.snapshot(t, native.MailboxStream)
	n := o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
	registration := n.Register(restoreTopic)
	later := r.publish(t, restoreTopic, bus.Stream)
	boundary := r.lastSeq(t, bus.Stream)
	if first >= registration || registration >= later || later != boundary {
		t.Fatalf("the rebuild fixture has kept %d, registration %d, later copy %d and boundary %d; want kept < registration < later == boundary", first, registration, later, boundary)
	}
	before, ok := r.checkpoint(t, 1)
	if !ok || before.SourceSeq != first {
		t.Fatalf("before the restore, partition 1's checkpoint is %+v (present %t); want the kept source at %d", before, ok, first)
	}
	notifications := r.streamID(t, bus.Stream)
	term := o.owner.Term()
	const restored, recovery = "mailboxes-restored", "restore-mailboxes-close"
	r.restore(t, native.MailboxStream, snap, restored, recovery)
	r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, term)
	// The rebuild in place reads its boundary once its own sync record, stored after the restore,
	// has landed, and the fixture stores nothing after that record.
	rebuiltThrough := func() uint64 {
		t.Helper()
		synced := r.syncRecord(t, "O")
		if synced <= later {
			t.Fatalf("O's sync record lies at %d, at or below the later copy at %d; want it stored after the restore", synced, later)
		}
		return synced
	}
	refused := false
	if refuseClose {
		held := o.proxy.Withhold(stateSubject(listenerwire.CheckpointKey(1)), `"mailbox_stream_id":"`+restored+`"`)
		defer held.Drop()
		turned := make(chan error, 1)
		go func() { turned <- o.owner.Turn(ctx) }()
		var turnErr error
		select {
		case <-held.Held():
			turnErr = func() error {
				raise := r.limitMessageSize(t, stateStream, 1)
				defer raise()
				held.Release()
				return testwait.Receive(t, "the automatic rebuild's refused closing checkpoint", turned)
			}()
			refused = true
		case turnErr = <-turned:
		}
		if turnErr != nil || o.owner.Err() != nil || o.owner.Term() != term {
			t.Fatalf("the refused closing checkpoint deposed its owner: Turn %v, owner %v, term %d; want no errors and term %d", turnErr, o.owner.Err(), o.owner.Term(), term)
		}
		boundary = rebuiltThrough()
		if refused {
			checkpoint, ok := r.checkpoint(t, 1)
			if !ok || checkpoint.SourceSeq != first || checkpoint.OpenRebuild == nil {
				t.Fatalf("the refused closing checkpoint changed durable progress: %+v (present %t); want kept %d with its rebuild open", checkpoint, ok, first)
			}
		}
		for turn := range 3 {
			if err := o.owner.Turn(ctx); err != nil || o.owner.Err() != nil || o.owner.Term() != term {
				t.Fatalf("closing-checkpoint retry Turn %d deposed its owner: Turn %v, owner %v, term %d; want no errors and term %d", turn+1, err, o.owner.Err(), o.owner.Term(), term)
			}
			checkpoint, ok := r.checkpoint(t, 1)
			if ok && checkpoint.SourceSeq == boundary && checkpoint.OpenRebuild == nil {
				break
			}
		}
	} else {
		if err := o.owner.Turn(ctx); err != nil {
			t.Fatalf("the automatic rebuild's only Turn: %v", err)
		}
		boundary = rebuiltThrough()
	}
	checkpoint, ok := r.checkpoint(t, 1)
	if !ok {
		t.Fatal("the automatic rebuild left no durable checkpoint")
	}
	if checkpoint.SourceStreamID != notifications {
		t.Fatalf("the automatic rebuild's durable checkpoint source identity is %q; want %q", checkpoint.SourceStreamID, notifications)
	}
	if checkpoint.SourceSeq != boundary {
		t.Fatalf("the automatic rebuild's durable checkpoint source sequence is %d; want rebuild boundary %d", checkpoint.SourceSeq, boundary)
	}
	if checkpoint.MailboxStreamID != restored {
		t.Fatalf("the automatic rebuild's durable checkpoint mailbox identity is %q; want %q", checkpoint.MailboxStreamID, restored)
	}
	if checkpoint.RecoveryID != recovery {
		t.Fatalf("the automatic rebuild's durable checkpoint recovery is %q; want %q", checkpoint.RecoveryID, recovery)
	}
	if checkpoint.OpenRebuild != nil {
		t.Fatalf("the automatic rebuild's durable checkpoint still has an open rebuild: %+v", checkpoint.OpenRebuild)
	}
	if checkpoint.OpenCopyFloorSeq != nil {
		t.Fatalf("the automatic rebuild's durable checkpoint still has an open-copy floor: %d", *checkpoint.OpenCopyFloorSeq)
	}
	if o.owner.Term() != term {
		t.Fatalf("the automatic rebuild changed the owner's term to %d; want %d", o.owner.Term(), term)
	}
	if o.owner.Settled() != boundary {
		t.Fatalf("the automatic rebuild settled through %d; want rebuild boundary %d", o.owner.Settled(), boundary)
	}
	if o.owner.Committed() != boundary {
		t.Fatalf("the automatic rebuild committed through %d; want rebuild boundary %d", o.owner.Committed(), boundary)
	}
	if refuseClose && !refused {
		t.Fatal("the automatic rebuild closed its checkpoint without exercising the write refusal")
	}
	r.requireLog(t, mailboxOf(t, o.c.SID, o.c.Ctx),
		native.MarkerRegistration, copyAt(notifications, first),
		"gap "+native.GapKindStreamReplaced, native.MarkerRegistration,
		copyAt(notifications, later), native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireLog(t, mailboxOf(t, n.SID, n.Ctx),
		native.MarkerRegistration, copyAt(notifications, later), native.MarkerRegistration, native.MarkerRebuildComplete)
}

// A live owner's unchanged context must survive a clean takeover even when an in-place restore
// removed its stored key. The clock stays fixed so a later presence or absence clock cannot hide
// a missing write. Restoring only ENVOY_MAILBOXES leaves the state key intact as a comparison.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAKeyAnInPlaceRestoreOfTheStateTookAwayIsStoredAgainBeforeACleanTakeover(t *testing.T) {
	for _, row := range []struct {
		name   string
		stream string
	}{
		{name: "envoy_fanout", stream: stateStream},
		{name: "ENVOY_MAILBOXES", stream: native.MailboxStream},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			at := &pointClock{at: time.Now().UTC()}
			configure := func(cfg scan.Config) scan.Config {
				cfg.Clock, cfg.CheckpointEvery, cfg.Batch = at.clock(), time.Hour, 10000
				return cfg
			}
			o := confirmingOwnerOf(t, r.world, configure, reconnecting()...)
			ctx := testnats.Context(t)
			o.decideThrough(t, o.c.Register(restoreTopic))
			first := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, first)
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatalf("setup: commit the source before N's registration: %v", err)
			}
			ownKey := store.ContextPrefix(1) + o.c.SID + "." + o.c.Ctx
			ownValue, _, ok := r.stateAt(t, ownKey)
			if !ok {
				t.Fatal("setup: A's first context has no stored key before the snapshot")
			}
			snap := r.snapshot(t, row.stream)
			n := o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
			key := protocol.ContextKey{Session: n.SID, Context: n.Ctx}
			stateKey := store.ContextPrefix(1) + n.SID + "." + n.Ctx
			if _, _, ok := r.stateAt(t, stateKey); ok {
				t.Fatal("setup: N's context key was already present at the snapshot")
			}
			registration := n.Register(restoreTopic)
			subject, err := native.ContextSubject(n.SID, n.Ctx)
			if err != nil {
				t.Fatalf("setup: N's head subject: %v", err)
			}
			o.decideOnThrough(t, subject, r.lastSeq(t, bus.Stream))
			later := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, later)
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatalf("setup: commit N's context key: %v", err)
			}
			before := o.owner.State()
			value, ok := store.ContextStateValue(before.Contexts[key], before.Presence[n.SID])
			if !ok || value.Status != listenerwire.FanoutContextStatusRegistered || value.Cut == nil || *value.Cut != registration {
				t.Fatalf("setup: A holds N as %+v; want its registration at %d", value, registration)
			}
			data, _, ok := r.stateAt(t, stateKey)
			if !ok {
				t.Fatal("setup: N's context key was not committed before the restore")
			}
			stored, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](data)
			if err != nil || !reflect.DeepEqual(stored, value) {
				t.Fatalf("setup: N's committed value is %+v, %v; want A's unchanged value %+v", stored, err, value)
			}
			checkpoint, ok := r.checkpoint(t, 1)
			if !ok || checkpoint.SourceSeq != later || checkpoint.OpenRebuild != nil {
				t.Fatalf("setup: before the restore, checkpoint %+v (present %t); want %d with no open rebuild", checkpoint, ok, later)
			}
			notifications := checkpoint.SourceStreamID
			term := o.owner.Term()
			const restored, recovery = "restore-unchanged-key", "restore-unchanged-key-1"
			r.restore(t, row.stream, snap, restored, recovery)
			r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, term)
			_, _, present := r.stateAt(t, stateKey)
			if want := row.stream != stateStream; present != want {
				t.Fatalf("setup: after the restore, N's context key is present %t; want %t", present, want)
			}
			if data, _, ok := r.stateAt(t, ownKey); !ok || string(data) != string(ownValue) {
				t.Fatal("setup: the restore changed A's first context key")
			}
			if row.stream == stateStream {
				if checkpoint, ok := r.checkpoint(t, 1); !ok || checkpoint.SourceSeq != first {
					t.Fatalf("setup: the restored checkpoint is %+v (present %t); want the source before N at %d", checkpoint, ok, first)
				}
			}
			if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
				t.Fatalf("setup: A's recovery in place began %t, %v; want a rebuild", began, err)
			}
			checkpoint, ok = r.checkpoint(t, 1)
			if !ok || checkpoint.OpenRebuild == nil || checkpoint.SourceSeq != later {
				t.Fatalf("setup: the in-place recovery stored checkpoint %+v (present %t); want %d with an open rebuild", checkpoint, ok, later)
			}
			if err := o.owner.Turn(ctx); err != nil {
				t.Fatalf("setup: finish A's rebuild and its closing commit: %v", err)
			}
			checkpoint, ok = r.checkpoint(t, 1)
			if !ok || checkpoint.SourceStreamID != notifications || checkpoint.SourceSeq < later || checkpoint.RecoveryID != recovery ||
				checkpoint.OpenRebuild != nil || checkpoint.OpenCopyFloorSeq != nil {
				t.Fatalf("setup: A's stored closing checkpoint is %+v (present %t); want the recovery %s closed at or past %d", checkpoint, ok, recovery, later)
			}
			if o.owner.Err() != nil || o.owner.Term() != term || o.owner.Committed() != checkpoint.SourceSeq || o.owner.Settled() != checkpoint.SourceSeq {
				t.Fatalf("setup: A after the rebuild has error %v, term %d, committed %d and settled %d; want term %d at checkpoint %d",
					o.owner.Err(), o.owner.Term(), o.owner.Committed(), o.owner.Settled(), term, checkpoint.SourceSeq)
			}
			after := o.owner.State()
			unchanged, ok := store.ContextStateValue(after.Contexts[key], after.Presence[n.SID])
			if !ok || !reflect.DeepEqual(unchanged, value) {
				t.Fatalf("setup: N's value moved during the rebuild from %+v to %+v", value, unchanged)
			}
			if err := o.owner.Drain(ctx); err != nil {
				t.Fatalf("setup: stop A cleanly: %v", err)
			}
			conn, proxy := r.rig.ConnectFanout(t, 1)
			b, err := scan.ActivateRouted(ctx, conn, configure(routedConfig(holderB, r.rig.KeepPinned(t, proxy.URL()))), 1)
			if err != nil {
				t.Fatalf("setup: B's clean takeover: %v", err)
			}
			t.Cleanup(b.Close)
			if state, ok := b.State().Contexts[key]; !ok || state.Status != listenerwire.FanoutContextStatusRegistered || state.Cut != registration {
				t.Errorf("B's recovered state does not hold N's registered context at its original cut")
			}
			if _, _, ok := r.stateAt(t, stateKey); !ok {
				t.Errorf("envoy_fanout does not hold N's context key after the clean takeover")
			}
		})
	}
}

// A restarted owner rebuilds through ENVOY_NOTIFICATIONS' tail, past its checkpoint, and loses no
// copy. Owner A copies s1 and checkpoints it with a recovery point; ENVOY_MAILBOXES is snapshotted;
// A copies s2 and checkpoints it, then copies s3, which no checkpoint covers. ENVOY_MAILBOXES is
// restored from the snapshot, which lacks the copies of s2 and s3. Owner B recovers from the point
// at s1: its rebuild runs past s2, the checkpoint, through the stream's tail, so rebuild_complete
// follows the copies of s2 and s3.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestARestartedOwnerRebuildsThroughTheStreamsTailBeforeRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw, at := fixturePointOwner(t, r)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s1)
	point := requireFixturePoint(t, r, 0, at, s1, r.lastOn(t, native.MailboxStream, mailbox))
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.processNew(t, aArm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s2)
	atCheckpoint := aArm.State()
	s3 := r.processNew(t, aArm, restoreTopic)
	link := r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

	var logs logtest.Recorder
	cfg := config(0, holderB)
	cfg.Logger = slog.New(&logs)
	b, _, _ := r.acquire(t, 1, cfg)
	rec, _ := r.recoverAndRebuild(t, writerOf(t, b, 0), atCheckpoint)
	point.requireRecovery(t, rec, &logs, link.RestoredThrough)
	if rec.Through < s3 {
		t.Fatalf("the restarted owner's rebuild ends at %d, want at or past s3, at %d", rec.Through, s3)
	}
	notifications := r.streamID(t, bus.Stream)
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced,
		copyAt(notifications, s2), copyAt(notifications, s3), native.MarkerRegistration, native.MarkerRebuildComplete)
}

// After a restore of ENVOY_NOTIFICATIONS the rebuild starts no higher than restored_through and runs
// through the stream's tail. Owner A copies s1; ENVOY_NOTIFICATIONS is snapshotted; A copies s2 and
// s3 and checkpoints s3. The stream is restored under a new identity, losing s2 and s3, and new
// sources n1 and n2 take their sequences. Owner B recovers: its rebuild starts at s1,
// restored_through, not at the old checkpoint's sequence, and decides n1 and n2 before
// rebuild_complete.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestANotificationsRestoreRebuildsTheNewSourcesBeforeRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	snap := r.snapshot(t, bus.Stream)
	s2 := r.processNew(t, aArm, restoreTopic)
	s3 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s3)
	atCheckpoint := aArm.State()
	old := r.streamID(t, bus.Stream)
	const restored = "notifications-restored"
	link := r.restore(t, bus.Stream, snap, restored, "restore-notifications-1")
	if link.RestoredThrough != s1 {
		t.Fatalf("the restored stream's last sequence is %d, want s1's, %d", link.RestoredThrough, s1)
	}
	n1 := r.publish(t, restoreTopic, bus.Stream)
	n2 := r.publish(t, restoreTopic, bus.Stream)

	_, bw := r.owner(t, 1, holderB)
	rec, _ := r.recoverAndRebuild(t, bw, atCheckpoint)
	if rec.After.Seq != link.RestoredThrough || rec.Through < n2 {
		t.Fatalf("the rebuild after the restore runs from %d to %d, want from restored_through, %d, past n2, at %d", rec.After.Seq, rec.Through, link.RestoredThrough, n2)
	}
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(old, s1), copyAt(old, s2), copyAt(old, s3),
		"gap "+native.GapKindStreamReplaced,
		copyAt(restored, n1), copyAt(restored, n2), native.MarkerRegistration, native.MarkerRebuildComplete)
}

// On a new identity of ENVOY_NOTIFICATIONS, no checkpoint of the old identity is reused, and a gap
// marker is stored before later copies. Contexts c1 and c2 follow a topic; owner A copies s1; the
// stream is snapshotted; A copies s2 and checkpoints it, above the snapshot's tail; the stream is
// restored under a new identity, losing s2, and a new source n1 takes s2's sequence, the
// checkpoint's own. Owner B recovers: the rebuild starts at restored_through under the new identity,
// never after the old checkpoint's sequence, and decides n1 before rebuild_complete, with a digest
// of its own beside s2's copy; each mailbox holds a stream_replaced marker naming the new identity
// at the first sequence past both the checkpoint and the restored tail, before n1's copy.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestANewSourceIdentityReusesNoCheckpointAndMarksTheGap(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2 := ctxN(1), ctxN(2)
	r.register(t, aArm, c1, restoreTopic)
	r.register(t, aArm, c2, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	snap := r.snapshot(t, bus.Stream)
	s2 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s2)
	old := r.streamID(t, bus.Stream)
	const restored = "notifications-restored"
	link := r.restore(t, bus.Stream, snap, restored, "restore-notifications-1")
	if link.RestoredThrough != s1 {
		t.Fatalf("the restored stream's last sequence is %d, want s1's, %d", link.RestoredThrough, s1)
	}
	n1 := r.publish(t, restoreTopic, bus.Stream)
	if n1 != s2 {
		t.Fatalf("the new source is at %d, want the checkpoint's sequence, %d", n1, s2)
	}

	_, bw := r.owner(t, 1, holderB)
	rec, _ := r.recoverAndRebuild(t, bw, aArm.State())
	if want := (protocol.Position{StreamID: restored, Seq: s1}); rec.After != want {
		t.Fatalf("the rebuild starts after %+v, want restored_through under the new identity, %+v", rec.After, want)
	}
	for _, ctx := range []string{c1, c2} {
		mailbox := mailboxOf(t, sid(0), ctx)
		r.requireLog(t, mailbox,
			native.MarkerRegistration, copyAt(old, s1), copyAt(old, s2),
			"gap "+native.GapKindStreamReplaced,
			copyAt(restored, n1),
			native.MarkerRegistration, native.MarkerRebuildComplete)
		r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: restored, GapFirstSeq: s2 + 1})
		lost, later := r.copyIn(t, mailbox, old, s2), r.copyIn(t, mailbox, restored, n1)
		if natsgo.Header(lost.Header).Get(native.HeaderPublicationDigest) == natsgo.Header(later.Header).Get(native.HeaderPublicationDigest) {
			t.Fatalf("n1's copy in %s carries the digest of s2's, which the restore lost", mailbox)
		}
	}
}

// When retention passes the checkpoint, a retention gap marker is stored in each registered
// context's mailbox before later copies. Contexts c1 and c2 follow a topic; owner A copies s1 and
// checkpoints it; s2 and s3 are stored and not yet decided; ENVOY_NOTIFICATIONS' age limit then
// takes every message through s3, so the stream no longer holds the sources after the checkpoint.
// Owner B recovers: no restore is owed and nothing is rebuilt, and each mailbox holds a retention
// marker at the first source after the checkpoint, before the copy of a later source.
func TestRetentionPastTheCheckpointPutsARetentionMarkerBeforeLaterCopies(t *testing.T) {
	r := &restoreRig{world: startWorld(t), records: map[uint64]protocol.ContextRecord{}}
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2 := ctxN(1), ctxN(2)
	r.register(t, aArm, c1, restoreTopic)
	r.register(t, aArm, c2, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	r.publish(t, restoreTopic, bus.Stream)
	s3 := r.publish(t, restoreTopic, bus.Stream)
	fanouttest.AgeOut(t, r.ops, s3+1)
	notifications := r.streamID(t, bus.Stream)

	_, bw := r.owner(t, 1, holderB)
	rec, bArm := r.recoverAndRebuild(t, bw, aArm.State())
	if len(rec.Restores) != 0 || rec.Through != rec.After.Seq || rec.After.Seq < s3 {
		t.Fatalf("the recovery is %+v, want no restore and no rebuild, starting past %d, which age took", rec, s3)
	}
	s4 := r.processNew(t, bArm, restoreTopic)
	for _, ctx := range []string{c1, c2} {
		mailbox := mailboxOf(t, sid(0), ctx)
		r.requireLog(t, mailbox,
			native.MarkerRegistration, copyAt(notifications, s1),
			"gap "+native.GapKindRetention,
			copyAt(notifications, s4))
		r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindRetention, GapStreamID: notifications, GapFirstSeq: s1 + 1})
	}
}

// (dl10) Retention past the checkpoint is decided by ENVOY_NOTIFICATIONS' first sequence alone,
// never by a read that answers no message. Owner A copies s1 and checkpoints it, and s2 is stored.
// Owner B recovers while every message get of s2 through its connection answers no message, as a
// deposed leader or a failed load answers it, and the stream's first sequence is at or below s2:
// the recovery owes no gap marker and starts after s1, and B copies s2 and checkpoints it. Once
// retention has taken every message through s3, the stream's first sequence is above the source
// after B's checkpoint: owner C's recovery owes a retention marker there, which each mailbox holds
// before the copy of a later source.
func TestRetentionIsDecidedByTheFirstSequenceAndNeverByANoMessageRead(t *testing.T) {
	r := &restoreRig{world: startWorld(t), records: map[uint64]protocol.ContextRecord{}}
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	notifications := r.streamID(t, bus.Stream)
	mailbox := mailboxOf(t, sid(0), c1)

	b, _, bProxy := r.acquire(t, 1, config(0, holderB))
	bw := writerOf(t, b, 0)
	for _, read := range []string{readFrom(s2, ""), fmt.Sprintf(`{"seq":%d}`, s2)} {
		bProxy.NoMessageAnswers(t, notificationsGet, read, testnats.UntilReleased)
	}
	rec, bArm := r.recoverAndRebuild(t, bw, aArm.State())
	if len(rec.Gaps) != 0 || rec.After.Seq != s1 {
		t.Fatalf("the recovery with every read of s2 answering no message is %+v, want no gap marker and its start after s1, %d", rec, s1)
	}
	r.process(t, bArm, s2)
	r.commit(t, b, bw, s2)
	r.requireLog(t, mailbox, native.MarkerRegistration, copyAt(notifications, s1), copyAt(notifications, s2))

	s3 := r.publish(t, restoreTopic, bus.Stream)
	fanouttest.AgeOut(t, r.ops, s3+1)
	_, cw := r.owner(t, 0, holderC)
	rec, cArm := r.recoverAndRebuild(t, cw, bArm.State())
	if want := (protocol.Position{StreamID: notifications, Seq: s2 + 1}); len(rec.Gaps) != 1 || rec.Gaps[0].Kind != native.GapKindRetention || rec.Gaps[0].Gap != want {
		t.Fatalf("the recovery once retention took the sources after the checkpoint owes %+v, want one retention marker at %+v", rec.Gaps, want)
	}
	s4 := r.processNew(t, cArm, restoreTopic)
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, s1), copyAt(notifications, s2),
		"gap "+native.GapKindRetention,
		copyAt(notifications, s4))
	r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindRetention, GapStreamID: notifications, GapFirstSeq: s2 + 1})
}

// familySubject is the daemon's agent-input family subject of the tests' project for the rig's
// session.
func familySubject(t *testing.T) string {
	t.Helper()
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		t.Fatalf("the project's token: %v", err)
	}
	subject, err := native.AgentInputSubject(token, sid(0), native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("the family subject: %v", err)
	}
	return subject
}

// After a source stream restore whose recovery record links the identities, a retained family
// source above the agent-input cut whose copy the restored mailbox stream lacks is rebuilt in
// order. A family source f0 is stored and taken as the cut; context c1 of the session registers;
// ENVOY_MAILBOXES is snapshotted; owner A copies the family source f1, above the cut, and
// checkpoints it; ENVOY_NOTIFICATIONS is snapshotted. One restore restores both streams under new
// identities, and a new family source f2 is stored. Owner B recovers with the cut mapped through
// the chain: c1's mailbox holds f1's rebuilt copy, then f2's copy, which the rebuild decides too,
// then rebuild_complete, and no copy of f0, at the cut.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestALinkedRestoreRebuildsARetainedFamilySourceAboveTheCut(t *testing.T) {
	r := startRestoreRig(t)
	family := familySubject(t)
	f0 := r.publish(t, family, bus.Stream)
	r.cut = &protocol.Position{StreamID: r.streamID(t, bus.Stream), Seq: f0}
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1)
	mailboxSnap := r.snapshot(t, native.MailboxStream)
	f1 := r.processNew(t, aArm, family)
	commitRecoveryPoint(t, r, a, aw, f1)
	old := r.streamID(t, bus.Stream)
	r.copyIn(t, mailbox, old, f1)
	notificationsSnap := r.snapshot(t, bus.Stream)
	const restored, recovery = "notifications-restored", "restore-both-1"
	r.restore(t, bus.Stream, notificationsSnap, restored, recovery)
	r.restore(t, native.MailboxStream, mailboxSnap, "mailboxes-restored", recovery)
	f2 := r.publish(t, family, bus.Stream)

	_, bw := r.owner(t, 1, holderB)
	rec, _ := r.recoverAndRebuild(t, bw, aArm.State())
	if want := (protocol.Position{StreamID: restored}); rec.After != want {
		t.Fatalf("the rebuild starts after %+v, want %+v: no recovery point covers only what the restored %s holds", rec.After, want, native.MailboxStream)
	}
	r.requireLog(t, mailbox,
		native.MarkerRegistration,
		"gap "+native.GapKindStreamReplaced, "gap "+native.GapKindStreamReplaced,
		native.MarkerRegistration, copyAt(restored, f1), copyAt(restored, f2),
		native.MarkerRegistration, native.MarkerRebuildComplete)
}

// With a source stream restore whose restored_through is below the agent-input cut, a restored
// family source at or below restored_through stays excluded, while a new family source above it is
// routed, though its sequence is at or below the cut's. Context c1 of the session registers and
// owner A checkpoints it; a family source f1 is stored; ENVOY_NOTIFICATIONS is snapshotted; f2 and
// f3 are stored, and the cut is taken at f3. The restore keeps f1 and loses f2 and f3, and a new
// family source n1 takes f2's sequence. Owner B recovers with the cut mapped through the chain to
// restored_through and decides f1 and n1 in its rebuild: c1's mailbox holds n1's copy and no copy
// of f1, then rebuild_complete.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestARestoredThroughBelowTheCutRoutesOnlyNewFamilySources(t *testing.T) {
	r := startRestoreRig(t)
	family := familySubject(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1)
	r.commit(t, a, aw, aArm.State().Applied.Seq)
	f1 := r.publish(t, family, bus.Stream)
	snap := r.snapshot(t, bus.Stream)
	r.publish(t, family, bus.Stream)
	f3 := r.publish(t, family, bus.Stream)
	r.cut = &protocol.Position{StreamID: r.streamID(t, bus.Stream), Seq: f3}
	const restored = "notifications-restored"
	link := r.restore(t, bus.Stream, snap, restored, "restore-notifications-1")
	if link.RestoredThrough != f1 {
		t.Fatalf("the restored stream's last sequence is %d, want f1's, %d", link.RestoredThrough, f1)
	}
	n1 := r.publish(t, family, bus.Stream)
	if n1 > f3 {
		t.Fatalf("the new family source is at %d, past the cut's sequence %d", n1, f3)
	}

	_, bw := r.owner(t, 1, holderB)
	r.recoverAndRebuild(t, bw, aArm.State())
	r.requireLog(t, mailbox,
		native.MarkerRegistration,
		"gap "+native.GapKindStreamReplaced,
		copyAt(restored, n1),
		native.MarkerRegistration, native.MarkerRebuildComplete)
}

// After a live owner's recovery in place from a restore of ENVOY_NOTIFICATIONS whose
// restored_through is below its accepted checkpoint, the owner's checkpoint goes on under the new
// identity from that checkpoint mapped through the chain, though below the sequence it accepted
// under the old one, and never back under either identity; and the old checkpoint acknowledges
// none of the restored stream's deliveries at the sequences it reuses until the owner has copied
// them and a checkpoint under the new identity covers them. Owner A copies s1; the stream is
// snapshotted; A copies s2 and s3, commits s3 and holds the delivery of s4, which it has not
// copied. The stream is restored under a new identity, keeping s1, and new sources n1 and n2 take
// s2's and s3's sequences. A, on a connection held meanwhile, reads the restore and drops s4's
// delivery with neither acknowledgement nor negative one: it is the replaced stream's, which no
// checkpoint under the new identity covers, and held it would keep the deliveries behind it
// unacknowledged. A holds the deliveries of n1 and n2 unacknowledged, recovers in place, rebuilds
// through the stream's tail, deciding n1 and n2, commits s1 under the new identity, and then
// commits n1 and n2, acknowledging each only then.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestALiveNotificationsRestoreMapsTheCheckpointAndDoesNotAcknowledgeReusedSequences(t *testing.T) {
	r := startRestoreRig(t)
	a, conn, proxy := r.acquireReconnecting(t, 0, config(0, holderA))
	aw := writerOf(t, a, 0)
	arm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c := ctxN(1)
	r.register(t, arm, c, restoreTopic)
	s1 := r.processNew(t, arm, restoreTopic)
	snap := r.snapshot(t, bus.Stream)
	s2 := r.processNew(t, arm, restoreTopic)
	s3 := r.processNew(t, arm, restoreTopic)
	r.commit(t, a, aw, s3)
	s4 := r.publish(t, restoreTopic, bus.Stream)
	var replacedAnswered []string
	if err := a.Hold(s4, store.Delivery{
		Ack: func() error { replacedAnswered = append(replacedAnswered, "ack"); return nil },
		Nak: func() error { replacedAnswered = append(replacedAnswered, "nak"); return nil },
	}); err != nil {
		t.Fatalf("hold the delivery at %d before the restore: %v", s4, err)
	}
	before := arm.State()
	old := r.streamID(t, bus.Stream)
	ctx := testnats.Context(t)
	regression := r.checkpointAt(t, a, aw, s2)
	if err := a.Advance(ctx, regression, nil); err == nil {
		t.Fatal("the owner accepted a checkpoint regression under the same identity")
	}
	const restored = "notifications-restored"
	r.restore(t, bus.Stream, snap, restored, "restore-notifications-1")
	n1 := r.publish(t, restoreTopic, bus.Stream)
	n2 := r.publish(t, restoreTopic, bus.Stream)
	if n1 != s2 || n2 != s3 {
		t.Fatalf("the restored stream reused %d and %d, want %d and %d", n1, n2, s2, s3)
	}
	holdWriter(t, conn, proxy)
	if found, err := aw.Restored(ctx); err != nil || !found {
		t.Fatalf("read the notifications restore after the hold: found %t, %v", found, err)
	}
	if len(replacedAnswered) != 0 {
		t.Fatalf("the replaced stream's delivery at %d was answered %v once the restore was read; want it dropped unanswered", s4, replacedAnswered)
	}
	var acknowledged []uint64
	for _, seq := range []uint64{n1, n2} {
		if err := a.Hold(seq, store.Delivery{Ack: func() error {
			acknowledged = append(acknowledged, seq)
			return nil
		}}); err != nil {
			t.Fatalf("hold the restored stream's delivery at %d: %v", seq, err)
		}
	}
	if len(acknowledged) != 0 {
		t.Fatalf("the old checkpoint acknowledged unread sources of the restored stream: %v", acknowledged)
	}
	rec, err := aw.RecoverInPlace(ctx, before.Applied)
	if err != nil {
		t.Fatalf("recover in place: %v", err)
	}
	if rec.After.Seq > s1 {
		t.Fatalf("the rebuild starts after %d, want at or before the mapped boundary %d", rec.After.Seq, s1)
	}
	before.Applied = rec.After
	rebuilt := r.arm(t, aw, rec.Chain, before)
	if err := aw.Rebuild(ctx, rec, rebuilt); err != nil {
		t.Fatalf("rebuild after the notifications restore: %v", err)
	}
	regression = r.checkpointAt(t, a, aw, s1-1)
	if err := a.Advance(ctx, regression, nil); err == nil {
		t.Fatal("the owner accepted a checkpoint below the mapped floor")
	}
	r.commit(t, a, aw, s1)
	if len(acknowledged) != 0 {
		t.Fatalf("the mapped checkpoint acknowledged unread sources: %v", acknowledged)
	}
	if rec.Through < n2 {
		t.Fatalf("the rebuild ends at %d, want at or past n2, at %d", rec.Through, n2)
	}
	r.commit(t, a, aw, n1)
	if !slices.Equal(acknowledged, []uint64{n1}) {
		t.Fatalf("acknowledged %v after copying and committing %d; want that source alone", acknowledged, n1)
	}
	r.commit(t, a, aw, n2)
	if !slices.Equal(acknowledged, []uint64{n1, n2}) {
		t.Fatalf("acknowledged %v, want the restored sources in order", acknowledged)
	}
	if err := a.Advance(ctx, r.checkpointAt(t, a, aw, n1), nil); err == nil {
		t.Fatal("the owner accepted a regression under the restored identity")
	}
	r.requireLog(t, mailboxOf(t, sid(0), c),
		native.MarkerRegistration, copyAt(old, s1),
		copyAt(old, s2), copyAt(old, s3),
		"gap "+native.GapKindStreamReplaced,
		copyAt(restored, n1), copyAt(restored, n2), native.MarkerRegistration, native.MarkerRebuildComplete)
}

// A scan owner that pulled and copied a source of ENVOY_NOTIFICATIONS but has not handed its
// delivery to the store owner drops that delivery, with neither acknowledgement nor negative one,
// once it reads a restore that replaced the stream: handed over under the restored identity, it
// would come first and keep every later delivery unacknowledged. Partition 1's owner copies and
// commits s1 to s3 and one more source, then pulls and copies s4 with no commit step. The stream
// is restored from a snapshot taken after s1, its durable is made again as provisioning makes it,
// and n1 and n2 take s2's and s3's sequences. The owner recovers in place, and its rebuild copies
// n1 and n2; the owner then takes their deliveries again from the recreated durable and commits,
// and the recreated durable's acknowledgement floor reaches n1 and n2 after that one commit, n1's
// acknowledgement first, while no acknowledgement or negative acknowledgement names s4.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAScanOwnerDropsThePulledDeliveriesOfAReplacedNotificationsStream(t *testing.T) {
	const partition, partitions = uint32(1), uint32(2)
	r := &restoreRig{world: startWorldOf(t, snapshotWorld, scan.Durable(partition)), records: map[uint64]protocol.ContextRecord{}}
	ctx := testnats.Context(t)
	makeDurable := func() {
		t.Helper()
		if _, err := r.ops.JetStream(bus.Stream).CreateConsumer(ctx, bus.Stream, scan.ConsumerConfig(partition)); err != nil {
			t.Fatalf("make partition %d's durable as provisioning does: %v", partition, err)
		}
	}
	makeDurable()
	// The owner reads the epoch of envoy_context_records' source at its activation, so the bucket
	// and its source exist before it.
	heads := fanouttest.ContextHeads(t, r.ops)
	conn, proxy := r.rig.ConnectFanout(t, 0, reconnecting()...)
	owner, err := activatePartition(ctx, conn, routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL())), partition)
	if err != nil {
		t.Fatalf("activate the owner of partition %d: %v", partition, err)
	}
	t.Cleanup(owner.Close)
	var session string
	for n := range uint32(10000) {
		if candidate := sid(n); native.FanoutPartition(candidate, partitions) == partition {
			session = candidate
			break
		}
	}
	if session == "" {
		t.Fatal("no fixture session belongs to the owner's partition")
	}
	c := heads.Context(session, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	copyThrough := func(seq uint64) {
		t.Helper()
		for owner.Settled() < seq {
			if err := owner.CopyStep(ctx); err != nil {
				t.Fatalf("copy through the source at %d: %v", seq, err)
			}
		}
	}
	commit := func() {
		t.Helper()
		if err := owner.CommitStep(ctx); err != nil {
			t.Fatalf("a commit step: %v", err)
		}
	}
	copyThrough(c.Register(restoreTopic))
	s1 := r.publish(t, restoreTopic, bus.Stream)
	copyThrough(s1)
	commit()
	snap := r.snapshot(t, bus.Stream)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	s3 := r.publish(t, restoreTopic, bus.Stream)
	copyThrough(s3)
	commit()
	// Wakes and the restore boundary's sync record can follow n2 in the restored stream. One more
	// committed source keeps s4's sequence above every restored message the owner acknowledges.
	copyThrough(r.publish(t, restoreTopic, bus.Stream))
	commit()
	s4 := r.publish(t, restoreTopic, bus.Stream)
	copyThrough(s4)
	r.restore(t, bus.Stream, snap, "notifications-restored", "restore-notifications-1")
	makeDurable()
	n1 := r.publish(t, restoreTopic, bus.Stream)
	n2 := r.publish(t, restoreTopic, bus.Stream)
	if n1 != s2 || n2 != s3 {
		t.Fatalf("the restored stream reused %d and %d, want %d and %d", n1, n2, s2, s3)
	}
	r.holdRenewedWriter(t, conn, proxy, partition, holderA, owner.Term())
	proxy.TakeSubjects(t)
	if began, err := owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("the owner's recovery in place after the restore: began %t, %v; want a rebuild", began, err)
	}
	for done := false; !done; {
		if done, err = owner.RebuildStep(ctx); err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of the rebuild in place: %v", err)
		}
	}
	commit()
	recreated, err := r.ops.JetStream(bus.Stream).Consumer(ctx, bus.Stream, scan.Durable(partition))
	if err != nil {
		t.Fatalf("open the recreated durable: %v", err)
	}
	awaitAcknowledged := func(seq uint64) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the recreated durable's acknowledgement floor to reach %d", seq), func() (uint64, bool) {
			info, err := recreated.Info(testnats.Context(t))
			if err != nil {
				return 0, false
			}
			return info.AckFloor.Stream, info.AckFloor.Stream >= seq
		})
	}
	// A copy step returns once it decides a new source or ctx ends. A deadline ends each step
	// that finds no new source while it takes repeat deliveries.
	delivered := testwait.Until(t, "the owner to take the recreated durable's deliveries through the rebuild's end", func() (uint64, bool) {
		attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := owner.CopyStep(attempt)
		cancel()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("take the recreated durable's deliveries again: %v", err)
		}
		info, err := recreated.Info(testnats.Context(t))
		if err != nil {
			return 0, false
		}
		return info.Delivered.Stream, info.Delivered.Stream >= owner.Settled()
	})
	if delivered >= s4 {
		t.Fatalf("the recreated durable delivered through %d, at or past s4's sequence %d, so an acknowledgement of a restored message could name s4", delivered, s4)
	}
	commit()
	awaitAcknowledged(n1)
	awaitAcknowledged(n2)
	var answered []uint64
	for _, subject := range proxy.TakeSubjects(t) {
		if seq, ok := acknowledgedSource(subject, scan.Durable(partition)); ok {
			if seq == s4 {
				t.Fatalf("the replaced stream's delivery of %d was answered on %s after the restore; want it dropped unanswered", s4, subject)
			}
			answered = append(answered, seq)
		}
	}
	if first, second := slices.Index(answered, n1), slices.Index(answered, n2); first < 0 || second <= first {
		t.Fatalf("the restored stream's deliveries were answered at %v; want %d before %d", answered, n1, n2)
	}
}

// acknowledgedSource is the stream sequence an acknowledgement subject of consumer names, and
// whether subject is one: nats-server's $JS.ACK.<stream>.<consumer>.<delivered>.<stream seq>.…, or
// the form with the domain and the account's hash before the stream.
func acknowledgedSource(subject, consumer string) (uint64, bool) {
	tokens := strings.Split(subject, ".")
	if len(tokens) < 2 || tokens[0] != "$JS" || tokens[1] != "ACK" {
		return 0, false
	}
	i := slices.Index(tokens, consumer)
	if i < 0 || i+2 >= len(tokens) {
		return 0, false
	}
	seq, err := strconv.ParseUint(tokens[i+2], 10, 64)
	return seq, err == nil
}

// The checkpoint does not include N's registration or the source after it. Restoring mailboxes
// removes N's uncheckpointed marker and copy, and puts a former holder's fence back. A forced
// restart recovers only the checkpoint's state; its rebuild, which runs through the stream's tail,
// stores the first context's kept registration marker again at its own place, under the rebuild's
// id, then recopies N's registration and the retained eligible source. Both contexts are
// registered at the boundary, so each mailbox then gets the end-phase registration marker and
// rebuild_complete. N's cut is its recopied registration, and both its own-place and end-phase
// markers name that registration.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAForcedRestartRecopiesEveryEligibleSourceAboveTheCheckpoint(t *testing.T) {
	r := startRestoreRig(t)
	o := confirmingOwnerIn(t, r.world, reconnecting()...)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	first := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, first)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	snap := r.snapshot(t, native.MailboxStream)
	n := o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
	registration := n.Register(restoreTopic)
	o.decide(t, registration)
	later := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, later)
	if checkpoint, ok := r.checkpoint(t, 1); !ok || checkpoint.SourceSeq != first {
		t.Fatalf("checkpoint %+v, present %t; want the source before N at %d", checkpoint, ok, first)
	}
	r.acquire(t, 1, config(1, holderB))
	const recovery = "restore-forced-restart"
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", recovery)
	r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
	if _, err := o.owner.RecoverAfterHold(ctx); !errors.Is(err, store.ErrRestored) {
		t.Fatalf("the former holder whose copy fence was replaced: %v; want its restore stop", err)
	}
	o.owner.Close()
	conn, proxy := r.rig.ConnectFanout(t, 2)
	restarted, err := activateRouted(ctx, conn, routedConfig(holderC, r.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatalf("restart after the restored former fence: %v", err)
	}
	t.Cleanup(restarted.Close)
	if err := restarted.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	identity := r.streamID(t, bus.Stream)
	r.requireLog(t, mailboxOf(t, n.SID, n.Ctx),
		native.MarkerRegistration, copyAt(identity, later), native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireLog(t, mailboxOf(t, o.c.SID, o.c.Ctx),
		native.MarkerRegistration, copyAt(identity, first),
		"gap "+native.GapKindStreamReplaced, native.MarkerRegistration,
		copyAt(identity, later), native.MarkerRegistration, native.MarkerRebuildComplete)
	for _, key := range []protocol.ContextKey{{Session: o.c.SID, Context: o.c.Ctx}, {Session: n.SID, Context: n.Ctx}} {
		st, ok := restarted.State().Contexts[key]
		if !ok || st.CutStreamID == "" {
			t.Fatalf("the restarted owner holds no resolved registration of %+v: %+v (present %t)", key, st, ok)
		}
		for _, place := range []string{native.RebuildPlaceRebuilt, native.RebuildPlaceEnd} {
			r.requireMarkerID(t, mailboxOf(t, key.Session, key.Context), native.FanoutMarker{
				Kind: native.MarkerRegistration, SourceStreamID: st.CutStreamID, SourceSeq: st.Cut,
				RegistrationOrigin: st.RegistrationOrigin, RegistrationRevision: st.RegistrationRevision,
				NotificationsStreamID: identity,
				RebuildPlace:          place, RebuildRecoveryIDs: []string{recovery},
			})
		}
	}
	if state := restarted.State().Contexts[protocol.ContextKey{Session: n.SID, Context: n.Ctx}]; state.Cut != registration {
		t.Fatalf("N activates at %d, want its re-copied registration at %d", state.Cut, registration)
	}
}

// A kept recovery point cannot skip a source whose copy its mailbox identity never stored.
// A timeout and ErrRecoverInPlace retain the same queued debt, so a withheld publish tests
// the restore-time refusal without allowing its copy into the old image.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestARestoreWithAQueuedCopyKeepsNoRecoveryPointPastItsStoredSources(t *testing.T) {
	for _, row := range []struct {
		name         string
		held, window bool
	}{
		{name: "a queued copy at the first restore"},
		{name: "a queued copy before a held source", held: true},
		{name: "a queued copy before the commit after an earlier rebuild", window: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			testKeptPointStoredSources(t, row.held, row.window)
		})
	}
}

func testKeptPointStoredSources(t *testing.T, held, window bool) {
	t.Helper()
	r := startRestoreRig(t)
	fake := fixturePointClock(t)
	o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
		cfg.Clock = fake
		return cfg
	}, reconnecting()...)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	notifications := r.streamID(t, bus.Stream)
	mailboxes := r.streamID(t, native.MailboxStream)
	first := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, first)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("setup: commit the stored source at %d: %v", first, err)
	}
	covered := r.copyIn(t, mailbox, notifications, first).Sequence
	awaitFixturePoint(t, r, fake, first, covered)
	oldImage := r.snapshot(t, native.MailboxStream)
	images := map[string]testnats.StreamSnapshot{mailboxes: oldImage}
	if window {
		m0 := mailboxes
		link := r.restore(t, native.MailboxStream, oldImage, "queued-window-mailboxes", "queued-window-restore")
		r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
		if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
			t.Fatalf("setup: recover before the uncommitted window: began %t, %v", began, err)
		}
		finishEndRebuild(t, o.owner)
		if checkpoint, ok := r.checkpoint(t, 1); !ok || checkpoint.MailboxStreamID != m0 {
			t.Fatalf("setup: checkpoint after the earlier rebuild %+v (present %t); want the identity %s before its closing commit", checkpoint, ok, m0)
		}
		first, mailboxes = o.owner.Settled(), link.To
		oldImage = r.snapshot(t, native.MailboxStream)
		images[mailboxes] = oldImage
	}
	queued := r.publish(t, restoreTopic, bus.Stream)
	blocked := o.proxy.Withhold(mailbox, native.HeaderSourceSeq+": "+native.FormatSequence(queued))
	turnCtx, cancel := context.WithCancel(ctx)
	finished := make(chan error, 1)
	joined := false
	t.Cleanup(func() {
		cancel()
		blocked.Drop()
		if !joined {
			testwait.Receive(t, "the turn with the withheld copy to finish", finished)
		}
	})
	if err := o.owner.Offer(r.storedSource(t, queued)); err != nil {
		t.Fatalf("setup: offer the source whose copy will be refused: %v", err)
	}
	decided := queued
	var refused *testnats.ReplacedAnswers
	if held {
		subject, err := native.BrokerWakeSubject(o.c.SID)
		if err != nil {
			t.Fatalf("setup: build the held source's lane: %v", err)
		}
		decided = r.laneBlockWake(t, subject, 8633)
		refused = o.proxy.RefuseRequests(notificationsGet, fmt.Sprintf(`{"seq":%d}`, decided))
		t.Cleanup(refused.Release)
		if err := o.owner.Offer(r.storedSource(t, decided)); err != nil {
			t.Fatalf("setup: offer the source whose header read stays held: %v", err)
		}
	}
	go func() { finished <- o.owner.Turn(turnCtx) }()
	testwait.Until(t, "the queued source's copy to reach the proxy", func() (bool, bool) {
		select {
		case <-blocked.Held():
			return true, true
		default:
		}
		select {
		case err := <-finished:
			joined = true
			t.Fatalf("setup: the turn ended before its copy reached the proxy: %v", err)
		default:
		}
		return false, false
	})
	acceptedRestore := r.restore(t, native.MailboxStream, oldImage, "queued-accepted-mailboxes", "queued-accepted-restore")
	turnErr := testwait.Receive(t, "the turn whose copy cannot store during the restore", finished)
	joined = true
	blocked.Drop()
	cancel()
	if turnErr != nil || o.owner.Err() != nil || o.owner.Settled() != first ||
		o.owner.DecidedThrough() != decided || o.owner.State().Applied.Seq != queued {
		t.Fatalf("setup: refused copy left turn error %v, owner error %v, settled %d, decided %d and applied %d; want settled %d, decided %d and queued source %d applied", turnErr, o.owner.Err(), o.owner.Settled(), o.owner.DecidedThrough(), o.owner.State().Applied.Seq, first, decided, queued)
	}
	if refused != nil {
		if refused.Requests() == 0 {
			t.Fatal("setup: the later source's raw header read was not refused")
		}
		refused.Release()
	}
	if got := r.mailboxLog(t, mailbox); slices.Contains(got, copyAt(notifications, queued)) {
		t.Fatalf("setup: the old mailbox image contains the withheld source's copy: %q", got)
	}
	r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
	if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("setup: recover with the refused source still queued: began %t, %v; want a rebuild", began, err)
	}
	for o.owner.Settled() < queued {
		done, err := o.owner.RebuildStep(ctx)
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("setup: rebuild the refused copy: %v", err)
		}
		if done {
			t.Fatalf("setup: the rebuild ended at %d before the refused source at %d", o.owner.Settled(), queued)
		}
	}
	r.copyIn(t, mailbox, notifications, queued)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("setup: commit kept progress after rebuilding the queued copy: %v", err)
	}
	kept, ok := r.checkpoint(t, 1)
	if !ok || kept.CoveredCopySeq == nil || kept.OpenRebuild == nil ||
		kept.OpenRebuild.StreamID != notifications || *kept.CoveredCopySeq > acceptedRestore.RestoredThrough {
		t.Fatalf("setup: kept checkpoint %+v (present %t); want an open rebuild under %s with coverage retained by the old image through %d", kept, ok, notifications, acceptedRestore.RestoredThrough)
	}
	at := fake.Now().Truncate(time.Minute).Add(time.Minute + time.Second)
	fake.Set(at)
	key := pointKeyOf(1, kept.MailboxStreamID, notifications, *kept.CoveredCopySeq, at)
	point := testwait.Until(t, "the kept recovery point at "+key, func() (storedPoint, bool) {
		point, ok := r.points(t, 1)[key]
		return point, ok
	})
	if point.Start > first {
		t.Errorf("kept point %s under %s starts at %d, past the last source %d settled at acceptance; queued source %d had no stored copy", key, kept.MailboxStreamID, point.Start, first, queued)
	}
	finishEndRebuild(t, o.owner)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("setup: commit after the accepted rebuild ended: %v", err)
	}
	if closed, ok := r.checkpoint(t, 1); !ok || closed.OpenRebuild != nil || closed.MailboxStreamID != acceptedRestore.To || closed.SourceSeq < queued {
		t.Fatalf("setup: checkpoint after the accepted rebuild %+v (present %t); want the rebuild closed under %s, at or past source %d", closed, ok, acceptedRestore.To, queued)
	}
	pointImage, ok := images[kept.MailboxStreamID]
	if !ok {
		t.Fatalf("kept checkpoint names mailbox identity %s, which matches no saved image before the accepted restore", kept.MailboxStreamID)
	}
	r.restore(t, native.MailboxStream, pointImage, "queued-point-mailboxes", "queued-point-restore")
	r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
	if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("setup: recover after restoring the kept point's image: began %t, %v; want a rebuild", began, err)
	}
	if after := o.owner.Settled(); after != point.Start {
		t.Fatalf("setup: the rebuild after restoring the kept point's image starts after %d; want the kept point's start %d", after, point.Start)
	}
	finishEndRebuild(t, o.owner)
	r.copyIn(t, mailbox, notifications, queued)
}
