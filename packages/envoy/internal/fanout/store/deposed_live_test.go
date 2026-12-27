//go:build natslive

package store_test

import (
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// (dl6) A mailbox-fence install's read of the versions older than the fence's current one answers
// no message, as a deposed leader whose prefix ends below them or a failed load answers it, and so
// does the client's read again (bus.ErrUnreadableSubject): the read decides nothing
// (store.ErrUndecided), and the install stores nothing, as after a delete no answer comes back
// for. A's refresh stopped after its store, leaving its older mailbox-fence version below its
// newest; B takes the owner key and installs its copy fence, and its first mailbox-fence install's
// read from the fence's first version answers no message, twice. The fence then
// holds A's two versions alone, never a third of B's. B's next install reads the older version,
// deletes it before its store, stores its own and leaves the version it replaced, A's newest, for
// its owner's cleanup after the partition's first copy: the fence holds A's newest and B's.
func TestAnOlderFenceVersionReadThatAnswersNoMessageStoresNothing(t *testing.T) {
	w := startWorld(t)
	const p = 0
	subject := native.MailboxFenceSubject(p)
	w.acquire(t, 0, config(p, holderA))
	leader := w.ops.Leader(native.MailboxStream)
	leftover, newest := fanouttest.StoreLeftover(t, leader, w.ops.JetStream(native.MailboxStream), native.MailboxStream, subject)

	b, _, proxy := w.contender(t, 1, config(p, holderB))
	takeKey(t, b)
	if err := b.InstallCopyFence(testnats.Context(t)); err != nil {
		t.Fatalf("B's copy fence: %v", err)
	}
	missing := proxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), fanouttest.NextRead(0, subject), 2)
	installed := b.InstallMailboxFence(testnats.Context(t))
	fanouttest.RequireReplaced(t, "the read of the mailbox fence's older version", missing)
	if got := fanouttest.FenceVersions(t, leader, native.MailboxStream, subject); len(got) != 2 || got[0] != leftover || got[1] != newest {
		t.Fatalf("after B's install whose read of the older version answered no message the mailbox fence holds versions at %v, want A's two alone, at %d and %d", got, leftover, newest)
	}
	if !errors.Is(installed, store.ErrUndecided) {
		t.Fatalf("B's mailbox-fence install whose read of the older version answered no message: %v, want it undecided", installed)
	}

	if err := b.InstallMailboxFence(testnats.Context(t)); err != nil {
		t.Fatalf("B's mailbox-fence install once its read answers: %v", err)
	}
	if got := w.requireVersions(t, native.MailboxStream, subject, 1, 2); got[0].seq != newest {
		t.Fatalf("after B's install the mailbox fence holds %+v, want A's newest at %d and B's", got, newest)
	}
}

// A missing exact read confirms neither ownership nor a collision. A raw-id attempt records one
// nonce and republishes; later failures keep that nonce and leave the source unsettled.
func TestADuplicateReadThatAnswersNoMessageRepublishesUnderAPersistedNonce(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, proxy := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, cw, src.Seq-1)
	write := copyTo(src, sid(p), ctxN(1))
	stored := storeOne(t, cw, write, src)
	missing := proxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), fanouttest.SeqRead(stored), 1)
	replacement := storeOne(t, cw, write, src)
	fanouttest.RequireReplaced(t, "the duplicate's unconfirmed exact read", missing)
	if replacement <= stored {
		t.Fatalf("the unconfirmed duplicate settled at %d, want a new copy after %d", replacement, stored)
	}
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	copyID := copyIDOf(t, digest, write.Mailbox)
	keys := w.nonceKeys(t, p)
	nonce, ok := keys[copyID]
	if len(keys) != 1 || !ok || len(nonce.Nonce) != 32 {
		t.Fatalf("the republish left nonce keys %+v, want one durable nonce", keys)
	}
	requireHeader(t, "the re-published logical copy", w.messageAt(t, native.MailboxStream, replacement), native.HeaderNatsMsgID, native.FanoutMsgIDPrefix+copyID+":"+nonce.Nonce)
	if cw.ForeignDuplicates() != 0 || cw.UnconfirmedDuplicates() != 1 {
		t.Fatalf("duplicate counts: foreign %d, unconfirmed %d; want 0 and 1", cw.ForeignDuplicates(), cw.UnconfirmedDuplicates())
	}
	if checkpoint, _ := w.checkpoint(t, p); checkpoint.SourceSeq != src.Seq-1 {
		t.Fatalf("the writer advanced the source checkpoint to %d before its caller settled it", checkpoint.SourceSeq)
	}
	if again := storeOne(t, cw, write, src); again != replacement {
		t.Fatalf("the persisted nonce stored again at %d, want %d", again, replacement)
	}
	messages := w.mailboxItems(t, write.Mailbox)
	if len(messages) != 2 {
		t.Fatalf("the mailbox holds %d application messages, want the original and one nonce retry", len(messages))
	}
}

// (dl4) A rebuild passes its restore boundary, and stores rebuild_complete, only at a read that
// returns a message above it: the boundary is a sequence the stream committed, so a read at or below
// it that answers no message, as a deposed leader or a failed load answers it, read again by the
// client with the same answer (bus.ErrUnreadableSubject), decides nothing
// (store.ErrUndecided), and the step is taken again. Owner A copies s1 into a context's mailbox and
// checkpoints it; ENVOY_MAILBOXES is snapshotted; A copies s2 and s3 and checkpoints s3; the stream
// is restored from the snapshot, which lacks the copies of s2 and s3. Owner B recovers, and its
// rebuild's first read answers no message: the step is undecided, counted once on the unreadable
// series of ENVOY_NOTIFICATIONS under writer fanout, and the mailbox holds no rebuild_complete and
// none of the missing copies. The steps taken again rebuild the copies of s2 and s3, and only then
// store rebuild_complete.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestARebuildReadThatAnswersNoMessageStoresNoRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.processNew(t, aArm, restoreTopic)
	s3 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s3)
	notifications := r.streamID(t, bus.Stream)
	mailbox := mailboxOf(t, sid(0), c1)
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

	cfg, registry := guarded(0, holderB)
	b, _, proxy := r.acquire(t, 1, cfg)
	bw := writerOf(t, b, 0)
	rec, err := bw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatalf("B's recovery: %v", err)
	}
	state := aArm.State().Clone()
	state.Applied = rec.After
	bArm := r.arm(t, bw, rec.Chain, state)
	rebuild, err := bw.StartRebuild(testnats.Context(t), rec, bArm)
	if err != nil {
		t.Fatalf("start B's rebuild: %v", err)
	}
	missing := proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.NextRead(rec.After.Seq+1, ">"), 2)
	done, stepped := rebuild.Step(testnats.Context(t))
	fanouttest.RequireReplaced(t, "the rebuild's first read", missing)
	if log := r.mailboxLog(t, mailbox); done || slices.Contains(log, native.MarkerRebuildComplete) {
		t.Fatalf("after the rebuild's read that answered no message, the step reports done %t and %s holds %q, want no rebuild_complete", done, mailbox, log)
	}
	if !errors.Is(stepped, store.ErrUndecided) {
		t.Fatalf("the rebuild's step whose read answered no message: %v, want it undecided", stepped)
	}
	if count, _ := guardSeries(t, registry, bus.Stream); count != 1 {
		t.Fatalf("the unreadable series of %s under writer %s is %d after the rebuild's unreadable read, want 1", bus.Stream, guardWriter, count)
	}
	for !done {
		if done, err = rebuild.Step(testnats.Context(t)); err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("B's rebuild step: %v", err)
		}
	}
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced,
		copyAt(notifications, s2), copyAt(notifications, s3),
		native.MarkerRegistration, native.MarkerRebuildComplete)
}

func TestTheTakeoverListsItsPartitionPrefixesTogether(t *testing.T) {
	w := startWorld(t)
	conn, _, proxy := w.fanout(t, 0)
	a, err := store.Acquire(testnats.Context(t), conn, config(0, holderA))
	if err != nil {
		t.Fatal(err)
	}
	_, witness, err := a.WitnessCheckpoint(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	index := proxy.Withhold(fanouttest.StreamInfo(fanouttest.StateStream), fanouttest.IndexRead(fanouttest.StateSubject("context.0.>")))
	authority := proxy.Withhold(fanouttest.StreamInfo(fanouttest.StateStream), fanouttest.IndexRead(fanouttest.StateSubject("authority.0.>")))
	done := make(chan error, 1)
	go func() {
		_, err := store.ReadState(ctx, &bus.Client{Conn: conn}, slog.Default(), witness, "context.0.", "authority.0.")
		done <- err
	}()
	testwait.Receive(t, "context inventory while authority is unanswered", index.Held())
	testwait.Receive(t, "authority inventory while context is unanswered", authority.Held())
	index.Release()
	authority.Release()
	if err := testwait.Receive(t, "the complete snapshot", done); err != nil {
		t.Fatal(err)
	}
}

func TestTheTakeoverDoesNotReadStateWrittenAboveItsWitness(t *testing.T) {
	w := startWorld(t)
	conn, _, proxy := w.fanout(t, 0)
	a, err := store.Acquire(testnats.Context(t), conn, config(0, holderA))
	if err != nil {
		t.Fatalf("acquire the partition: %v", err)
	}
	_, witness, err := a.WitnessCheckpoint(testnats.Context(t))
	if err != nil {
		t.Fatalf("witness the checkpoint: %v", err)
	}
	ctx := testnats.Context(t)
	index := proxy.Withhold(fanouttest.StreamInfo(fanouttest.StateStream),
		fanouttest.IndexRead(fanouttest.StateSubject("context.0.>")))
	done := make(chan error, 1)
	go func() {
		_, err := store.ReadState(ctx, &bus.Client{Conn: conn}, slog.Default(), witness, "context.0.")
		done <- err
	}()
	testwait.Receive(t, "the state's index request", index.Held())
	if _, err := w.ops.Leader(fanouttest.StateStream).PublishIfLastSubjectSequence(ctx, fanouttest.StateStream,
		bus.SubjectWrite{Subject: fanouttest.StateSubject("context.0.later"), Data: []byte("{}")}, "", 0); err != nil {
		t.Fatalf("store state after the witness: %v", err)
	}
	index.Release()
	if err := testwait.Receive(t, "the state read after a key moved above its witness", done); !errors.Is(err, store.ErrUndecided) {
		t.Fatalf("the state read answered %v, want it undecided rather than taking state above witness %d", err, witness)
	}
}
