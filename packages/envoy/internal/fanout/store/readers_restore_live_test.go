//go:build natslive

// The owner's readers of envoy_presence and envoy_session_positions across a restore of either
// bucket while they run, made again empty under a new identity or restored from a snapshot under a
// new identity with a recovery record, and across a stale answer of the bucket's leader that names
// the reader's identity with a lower last sequence. Each restore is the operator's
// (fanouttest.RestoreBucket, fanouttest.RecreateBucket, fanouttest.Reidentify), which makes the
// reader durables again as provisioning does.

package store_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// checkUntilPresent has reader check absence on core at at, again and again, until core holds
// sid's presence, and fails the test at a check that owes a write: a check that weighed absence
// before the reader read sid's presence. A check that does not get to weigh, as before the reader
// has reset after a restore, answers nothing and is made again.
func checkUntilPresent(t *testing.T, reader *store.PresenceReader, core *protocol.Partition, sid string, at time.Time) {
	t.Helper()
	testwait.Until(t, "an absence check after the reader read "+sid+"'s presence", func() (bool, bool) {
		writes, err := reader.CheckAbsence(testnats.Context(t), core, at)
		if err != nil {
			t.Fatalf("an absence check: %v", err)
		}
		for _, write := range writes {
			t.Fatalf("an absence check owes a %s of %s/%s naming revision %d: it weighed absence before the reader read %s's presence", write.Kind, write.Session, write.Context, write.Revision, sid)
		}
		_, ok := core.State().Presence[sid]
		return ok, ok
	})
}

// envoy_presence is made again empty under a new identity, its recovery record naming
// restored_through 0, while the owner's reader runs at the bucket's fourth sequence, and a session
// then writes its presence at the new identity's first sequence, below the reader's position, and
// another session at the sequences up to and past it. The reader's reads of the bucket's identity
// and last sequence are held back from before the restore until those writes are stored, so the
// first one the leader answers under the new identity names a last sequence past the reader's
// position. The reader reads the new identity whole: with the session's context left a minute
// short of the absence limit, no check of absence two minutes after the reader's first owes a
// retirement, and the core comes to hold the session's presence.
func TestAPresenceBucketMadeAgainEmptyWhileTheReaderRunsIsReadWhole(t *testing.T) {
	w := startWorld(t)
	const partitions = readerPartitions
	sid := sessionOf(t, "ses_present", 0, partitions)
	filler := sessionOf(t, "ses_filler", 1, partitions)
	for range 4 {
		w.putPresence(t, filler, "instance-filler")
	}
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
	before := reader.Applied()
	if want := (store.ReaderPosition{StreamID: w.streamID(t, "KV_"+native.PresenceBucket), Seq: 4}); before != want {
		t.Fatalf("the reader's position is %+v, want %+v", before, want)
	}

	const identity = "presence-made-again"
	// A read answered while the new identity's last sequence is below the reader's position shows
	// the restore by that last sequence alone, whatever the reader makes of the identity.
	held := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+native.PresenceBucket, "")
	fanouttest.RecreateBucket(t, w.ops, native.PresenceBucket, partitions, identity, "recreate-presence-1")
	presence := w.putPresence(t, sid, "instance-a")
	for w.putPresence(t, filler, "instance-filler") <= before.Seq {
	}
	testwait.Receive(t, "the reader's read of envoy_presence after the restore, held back", held.Held())
	held.Release()
	checkUntilPresent(t, reader, core, sid, now.Add(2*time.Minute))
	if got := reader.Applied(); got.StreamID != identity || got.Seq <= presence {
		t.Errorf("the reader's applied position is %+v, want past the session's presence at %d under %s", got, presence, identity)
	}
}

// staleInfo is the first of answers, each an answer of envoy_presence's leader to a stream info,
// whose last sequence is below below, failing the test unless there is one and it names identity.
func staleInfo(t *testing.T, answers []testnats.Answer, identity string, below uint64) testnats.Answer {
	t.Helper()
	for _, answer := range answers {
		var info struct {
			Config struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"config"`
			State struct {
				LastSeq uint64 `json:"last_seq"`
			} `json:"state"`
		}
		if err := json.Unmarshal(answer.Data, &info); err != nil {
			t.Fatalf("decode a recorded stream info of %s: %v", native.PresenceBucket, err)
		}
		if info.State.LastSeq < below {
			if got := info.Config.Metadata[bus.StreamIDMetadataKey]; got != identity {
				t.Fatalf("the recorded stream info at last sequence %d names the identity %q, want %q", info.State.LastSeq, got, identity)
			}
			return answer
		}
	}
	t.Fatalf("no recorded stream info of %s has a last sequence below %d", native.PresenceBucket, below)
	return testnats.Answer{}
}

// envoy_presence's leader answers a check of absence, and the reader's own read of the bucket after
// it, with an earlier answer of the reader's identity whose last sequence is below the reader's
// position, as a deposed leader answers from its older store: a purge never lowers a stream's last
// sequence, so only such a stale answer shows a lower one under an identity. The check weighs
// nothing on it, and the reader resets to read the bucket whole. A returned session's newest
// presence is stored at the leader meanwhile, its delivery held back: the check, two minutes after
// the reader's first on a clock its former owner left a minute short of the absence limit, owes no
// retirement, and once the leader answers again the reader reads the bucket whole and the core
// comes to hold the session's presence.
func TestALowerLastSequenceUnderTheReadersIdentityResetsTheReader(t *testing.T) {
	w := startWorld(t)
	const partitions = readerPartitions
	sid := sessionOf(t, "ses_returned", 0, partitions)
	filler := sessionOf(t, "ses_filler", 1, partitions)
	for range 2 {
		w.putPresence(t, filler, "instance-filler")
	}
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	info := "$JS.API.STREAM.INFO.KV_" + native.PresenceBucket
	recorded := proxy.RecordAnswers(info, "")
	durable := scan.ReaderDurable(native.PresenceBucket, 0)
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, durable, store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	core := nearLimit(t, sid, partitions)
	now := time.Now()
	if writes, err := reader.CheckAbsence(testnats.Context(t), core, now); err != nil || len(writes) > 0 {
		t.Fatalf("the first absence check answers %v, %v; want nothing before the clock has counted", writes, err)
	}
	for range 4 {
		w.putPresence(t, filler, "instance-filler")
	}
	if writes, err := reader.CheckAbsence(testnats.Context(t), core, now); err != nil || len(writes) > 0 {
		t.Fatalf("the absence check at the same time answers %v, %v; want nothing", writes, err)
	}
	before := reader.Applied()
	stale := staleInfo(t, recorded.Answers(), before.StreamID, before.Seq)

	held := proxy.Withhold("$JS.API.CONSUMER.MSG.NEXT.KV_"+native.PresenceBucket+"."+durable, "")
	testwait.Receive(t, "a pull of the reader, held back", held.Held())
	w.putPresence(t, sid, "instance-a")
	answered := proxy.StaleAnswers(info, "", testnats.UntilReleased, stale)
	writes, err := reader.CheckAbsence(testnats.Context(t), core, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("the absence check answered stale: %v", err)
	}
	for _, write := range writes {
		t.Fatalf("the absence check whose stream info was answered with a last sequence below the reader's %d owes a %s of %s/%s: it took that answer for the tail", before.Seq, write.Kind, write.Session, write.Context)
	}
	testwait.Until(t, "the reader's own read of the bucket after the check, answered stale too", func() (int, bool) {
		n := answered.Requests()
		return n, n >= 2
	})
	answered.Release()
	held.Release()
	// Each pull held back takes a delivery the reader never hears of once released; the reader
	// reads them again once a later delivery shows it the skipped ones.
	testwait.Until(t, "an absence check after the reader read the bucket whole", func() (bool, bool) {
		w.putPresence(t, filler, "instance-filler")
		writes, err := reader.CheckAbsence(testnats.Context(t), core, now.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("an absence check: %v", err)
		}
		for _, write := range writes {
			t.Fatalf("an absence check owes a %s of %s/%s: it weighed absence before the reader read %s's presence", write.Kind, write.Session, write.Context, sid)
		}
		_, ok := core.State().Presence[sid]
		return ok, ok
	})
}

// envoy_session_positions is restored from a snapshot under a new identity with a recovery record
// while the owner's reader runs, and handled positions are then written below the reader's
// position: the reader resumes at restored_through + 1 and counts a receipt for each handled write
// since the restore, and none for the handled write the restore brought back that the stream still
// holds. The bucket keeps one value of each key, so each handled write since the restore is of a
// key of its own after the restore. A reader that starts from a checkpoint position under the old
// identity does the same; one whose checkpoint names an identity the recovery record does not name
// as its predecessor starts past the last sequence.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAPositionsReaderResumesPastRestoredThroughUnderARestoredIdentity(t *testing.T) {
	w := startWorldOf(t, snapshotWorld)
	const partitions = readerPartitions
	sid := sessionOf(t, "ses_positions", 0, partitions)
	notifications := w.streamID(t, bus.Stream)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	reader, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's position reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	handled := func(seq uint64) func(*native.NativePosition) {
		return func(p *native.NativePosition) {
			p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, seq, seq, notifications, seq
		}
	}
	receipts := func(what string, want uint64) {
		t.Helper()
		testwait.Until(t, what, func() (uint64, bool) {
			got := reader.Receipts()
			return got, got >= want
		})
	}
	first, kept := w.positionWriter(t, sid, ctxN(1)), w.positionWriter(t, sid, ctxN(2))
	first.write(t, handled(1))
	kept.write(t, handled(1))
	receipts("the receipts of the first two handled writes", 2)
	snap := fanouttest.SnapshotBucket(t, w.ops, native.PositionsBucket)
	first.write(t, handled(2))
	kept.write(t, handled(2))
	receipts("the receipts of the handled writes after the snapshot", 4)
	before := reader.Position()

	const identity = "positions-restored"
	link := fanouttest.RestoreBucket(t, w.ops, native.PositionsBucket, snap, partitions, identity, "restore-positions-1")
	first.write(t, handled(3))
	w.positionWriter(t, sid, ctxN(3)).write(t, handled(1))
	if last := fanouttest.BucketLast(t, w.ops, native.PositionsBucket); last > before.Seq {
		t.Fatalf("the handled writes since the restore end at %d, want at or below the reader's position %d", last, before.Seq)
	}
	fence := w.positionWriter(t, sid, ctxN(9))
	fence.write(t, func(p *native.NativePosition) { p.Outcome, p.Repeats = native.OutcomeRepeat, p.Repeats+1 })
	last := fanouttest.BucketLast(t, w.ops, native.PositionsBucket)
	testwait.Until(t, "the reader's read of the repeat-only write after the restore's", func() (uint64, bool) {
		got := reader.DeliveredAgain()
		return got, got >= 1
	})
	if got := reader.Receipts(); got != 6 {
		t.Errorf("the reader counted %d receipts, want 6: four before the restore, one for each handled write since it and none for the %d it brought back", got, link.RestoredThrough)
	}
	if got, want := reader.Position(), (store.ReaderPosition{StreamID: identity, Seq: last}); got != want {
		t.Errorf("the reader's position is %+v, want %+v", got, want)
	}
	reader.Stop()

	successor, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 1), before)
	if err != nil {
		t.Fatalf("the position reader from the checkpoint position %+v: %v", before, err)
	}
	testwait.Until(t, "the successor's read of the repeat-only write after the restore's", func() (uint64, bool) {
		got := successor.DeliveredAgain()
		return got, got >= 1
	})
	successor.Stop()
	if got := successor.Receipts(); got != 2 {
		t.Errorf("from the checkpoint position %+v the reader counted %d receipts, want 2: one for each handled write since the restore", before, got)
	}
	unlinked, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 1), store.ReaderPosition{StreamID: "positions-unlinked", Seq: before.Seq})
	if err != nil {
		t.Fatalf("the position reader from an identity no record names: %v", err)
	}
	t.Cleanup(unlinked.Stop)
	if got, want := unlinked.Position(), (store.ReaderPosition{StreamID: identity, Seq: last}); got != want {
		t.Errorf("from an identity the recovery record does not name the reader starts at %+v, want %+v, past the last sequence", got, want)
	}
}

// envoy_presence is restored, while the owner's reader runs, from a snapshot under a new identity
// with a recovery record: the snapshot holds a session's older presence, and the owner's core holds
// that session's newest presence, stored after the snapshot. The reader reads the restored older
// presence, and the core keeps the newest one: no session's presence time, which its contexts'
// absence clocks count from, goes back to a restored bucket's older one.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestNoPresenceTimeGoesBackToARestoredBucketsOlderPresence(t *testing.T) {
	w := startWorldOf(t, snapshotWorld)
	const partitions = readerPartitions
	sid := sessionOf(t, "ses_restored", 0, partitions)
	w.putPresence(t, sid, "instance-a")
	snap := fanouttest.SnapshotBucket(t, w.ops, native.PresenceBucket)
	w.putPresence(t, sid, "instance-a")

	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	reader, err := owner.ReadPresence(testnats.Context(t), partitions, scan.ReaderDurable(native.PresenceBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	core := nearLimit(t, sid, partitions)
	now := time.Now()
	if _, err := reader.CheckAbsence(testnats.Context(t), core, now); err != nil {
		t.Fatalf("the absence check before the restore: %v", err)
	}
	newest, ok := core.State().Presence[sid]
	if !ok {
		t.Fatalf("the core holds no presence of %s before the restore", sid)
	}

	const identity = "presence-restored"
	link := fanouttest.RestoreBucket(t, w.ops, native.PresenceBucket, snap, partitions, identity, "restore-presence-1")
	want := store.ReaderPosition{StreamID: identity, Seq: link.RestoredThrough}
	testwait.Until(t, "an absence check after the reader read the restored bucket", func() (store.ReaderPosition, bool) {
		if _, err := reader.CheckAbsence(testnats.Context(t), core, now); err != nil {
			t.Fatalf("an absence check after the restore: %v", err)
		}
		got := reader.Applied()
		return got, got == want
	})
	if got := core.State().Presence[sid]; !got.Equal(newest) {
		t.Errorf("after the restored bucket's older presence the core holds %s as %s's newest presence, want %s: a presence time never goes back", got, sid, newest)
	}
}

// A running reader reads its bucket stream's identity and last sequence again at least once a
// minute of its owner's clock, so a new identity that no restore signal shows is seen within the
// minute: envoy_session_positions takes a new identity in place, with the recovery record of a
// recovery that kept the stream and its reader durables, so every delivery still follows the last.
// Within a minute of the owner's clock the reader resets past that record's restored_through, its
// position under the new identity, and counts the handled write after it once.
func TestARunningReaderReadsItsBucketsIdentityAgainWithinAMinute(t *testing.T) {
	w := startWorld(t)
	const partitions = readerPartitions
	sid := sessionOf(t, "ses_positions", 0, partitions)
	notifications := w.streamID(t, bus.Stream)
	fake := clocktest.New(time.Now())
	cfg := config(0, holderA)
	cfg.Clock = fake
	owner, _, _ := w.acquire(t, 0, cfg)
	reader, err := owner.ReadPositions(testnats.Context(t), partitions, scan.ReaderDurable(native.PositionsBucket, 0), store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's position reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	context := w.positionWriter(t, sid, ctxN(1))
	handled := func(seq uint64) func(*native.NativePosition) {
		return func(p *native.NativePosition) {
			p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, seq, seq, notifications, seq
		}
	}
	context.write(t, handled(1))
	testwait.Until(t, "the receipt of the handled write", func() (uint64, bool) {
		got := reader.Receipts()
		return got, got >= 1
	})

	const identity = "positions-recovered"
	link := fanouttest.Reidentify(t, w.ops, native.PositionsBucket, identity, "recover-positions-1")
	fake.Advance(time.Minute)
	testwait.Until(t, "the reader's position under the new identity", func() (store.ReaderPosition, bool) {
		got := reader.Position()
		return got, got.StreamID == identity
	})
	if got, want := reader.Position(), (store.ReaderPosition{StreamID: identity, Seq: link.RestoredThrough}); got != want {
		t.Errorf("the reader's position under the new identity is %+v, want %+v, past restored_through", got, want)
	}
	context.write(t, handled(2))
	testwait.Until(t, "the receipt of the handled write after the new identity", func() (uint64, bool) {
		got := reader.Receipts()
		return got, got >= 2
	})
	if got := reader.Receipts(); got != 2 {
		t.Errorf("the reader counted %d receipts, want 2: one for each handled write", got)
	}
}
