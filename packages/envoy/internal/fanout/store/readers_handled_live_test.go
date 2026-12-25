//go:build natslive

package store_test

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A positions reader opened with the handled replay (store.WithHandled) reads the bucket from its
// first message: a write below its counting start S, the sequence after the checkpoint's position,
// changes only its handled positions (a removal deleting its key) and never its position, its
// weighed write or its counts, so Position() never reads below S - 1; HandledComplete answers true
// once the replay has passed S - 1, with the message at S - 1 deleted and nothing after it too; a
// write at or past S counts as today and changes both. A restore of the bucket under the same
// identity that lost a key resets the reader, which clears its handled positions before it replays,
// so the lost key's value is gone.
func TestTheHandledReplayKeepsTheCheckpoint(t *testing.T) {
	w := startWorld(t)
	const partitions = readerPartitions
	sid := sessionOf(t, "ses_handled", 0, partitions)
	other := sessionOf(t, "ses_handled", 1, partitions)
	notifications := w.streamID(t, bus.Stream)
	mailboxes := w.streamID(t, native.MailboxStream)
	positions := "KV_" + native.PositionsBucket
	identity := w.streamID(t, positions)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	handled := func(seq uint64) func(*native.NativePosition) {
		return func(p *native.NativePosition) {
			p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, seq, seq, notifications, seq
		}
	}
	purge := func(t *testing.T, p *positionWriter) {
		t.Helper()
		s, err := w.ops.JetStream(positions).Stream(testnats.Context(t), positions)
		if err != nil {
			t.Fatalf("read %s: %v", positions, err)
		}
		if err := s.Purge(testnats.Context(t), jetstream.WithPurgeSubject("$KV."+native.PositionsBucket+"."+p.key)); err != nil {
			t.Fatalf("purge %s's message: %v", p.key, err)
		}
	}
	kept, removed, lost, gap := w.positionWriter(t, sid, ctxN(1)), w.positionWriter(t, sid, ctxN(2)), w.positionWriter(t, sid, ctxN(3)), w.positionWriter(t, sid, ctxN(4))
	keptRev := kept.write(t, handled(3))
	removed.write(t, handled(4))
	if err := removed.kv.Delete(testnats.Context(t), removed.key); err != nil {
		t.Fatalf("delete %s: %v", removed.key, err)
	}
	w.positionWriter(t, other, ctxN(1)).write(t, handled(9))
	snap := fanouttest.SnapshotBucket(t, w.ops, native.PositionsBucket)
	lostRev := lost.write(t, handled(5))
	last := gap.write(t, handled(6))
	purge(t, gap)
	recorded := store.ReaderPosition{StreamID: identity, Seq: last}

	reader, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 0), recorded, store.WithHandled())
	if err != nil {
		t.Fatalf("the owner's position reader with the handled replay: %v", err)
	}
	t.Cleanup(reader.Stop)
	requirePosition := func(t *testing.T, what string, want store.ReaderPosition) {
		t.Helper()
		if got := reader.Position(); got != want {
			t.Errorf("%s the reader's position is %+v, want %+v", what, got, want)
		}
	}
	requirePosition(t, "as the replay begins", recorded)
	awaitComplete := func(t *testing.T, what string) {
		t.Helper()
		testwait.Until(t, what, func() (bool, bool) {
			done, err := reader.HandledComplete(testnats.Context(t))
			if err != nil {
				t.Fatalf("HandledComplete: %v", err)
			}
			return done, done
		})
	}
	leadDurableFromStreamLeader(t, w.ops.JetStream(positions), positions, scan.ReaderDurable(native.PositionsBucket, 0))
	awaitComplete(t, "the handled replay to pass S - 1, the message there deleted and nothing after it")
	requireHandled := func(t *testing.T, sid, ctx string, want store.HandledPosition, found bool) {
		t.Helper()
		if got, ok := reader.Handled(sid, ctx); ok != found || got != want {
			t.Errorf("Handled(%s, %s) = %+v, %t; want %+v, %t", sid, ctx, got, ok, want, found)
		}
	}
	requireHandled(t, sid, ctxN(1), store.HandledPosition{Rev: keptRev, MailboxSeq: 3, MailboxStreamID: mailboxes}, true)
	requireHandled(t, sid, ctxN(2), store.HandledPosition{}, false)
	requireHandled(t, sid, ctxN(3), store.HandledPosition{Rev: lostRev, MailboxSeq: 5, MailboxStreamID: mailboxes}, true)
	requireHandled(t, sid, ctxN(4), store.HandledPosition{}, false)
	requireHandled(t, other, ctxN(1), store.HandledPosition{}, false)
	if r, f, a, wgh := reader.Receipts(), reader.RefusedReceipts(), reader.DeliveredAgain(), reader.Weighed(); r != 0 || f != 0 || a != 0 || wgh != 0 {
		t.Errorf("after the replay below S the reader counted receipts %d, refused %d, delivered again %d and weighed %d, want all 0", r, f, a, wgh)
	}
	requirePosition(t, "once the replay has passed S - 1", recorded)

	past := kept.write(t, handled(7))
	testwait.Until(t, "the receipt of the handled write past S", func() (uint64, bool) {
		got := reader.Receipts()
		return got, got >= 1
	})
	requireHandled(t, sid, ctxN(1), store.HandledPosition{Rev: past, MailboxSeq: 7, MailboxStreamID: mailboxes}, true)
	if got := reader.Receipts(); got != 1 {
		t.Errorf("the handled write past S counted %d receipts, want 1", got)
	}
	requirePosition(t, "after the write past S", store.ReaderPosition{StreamID: identity, Seq: past})

	// A recovery of the bucket under its identity that lost lost's write: the snapshot taken before
	// it restored in the stream's place with the snapshot's own configuration, identity and all, and
	// the reader durables made again.
	if err := w.ops.JetStream(positions).DeleteStream(testnats.Context(t), positions); err != nil {
		t.Fatalf("delete %s before its restore: %v", positions, err)
	}
	if err := testnats.RestoreStream(testnats.Context(t), w.ops.Conn(positions), positions, snap.Stream); err != nil {
		t.Fatalf("restore %s: %v", positions, err)
	}
	legacy, err := w.ops.Conn(positions).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitStreamCopies(t, legacy, positions, 3)
	fanouttest.ProvisionReaders(t, w.ops, partitions)
	if got := w.streamID(t, positions); got != identity {
		t.Fatalf("the restored %s is under %q, want its identity %q", positions, got, identity)
	}
	testwait.Until(t, "the reader's reset after the recovery under its identity, which lost a key", func() (bool, bool) {
		_, found := reader.Handled(sid, ctxN(3))
		return found, !found
	})
	leadDurableFromStreamLeader(t, w.ops.JetStream(positions), positions, scan.ReaderDurable(native.PositionsBucket, 0))
	awaitComplete(t, "the handled replay after the reset")
	requireHandled(t, sid, ctxN(1), store.HandledPosition{Rev: keptRev, MailboxSeq: 3, MailboxStreamID: mailboxes}, true)
}
