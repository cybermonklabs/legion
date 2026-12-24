//go:build natslive

// The partition's values of the mark series (MarkStats): the standing marks it owns, each with its
// marked_at, each marked session's oldest unhandled copy with their maximum and the age reads still
// pending, and the start guard's state with its last answer.

package scan_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// encodedOrFatal is encode's value, failing the test where it refuses.
func encodedOrFatal(t *testing.T, what string, encode func() ([]byte, error)) []byte {
	t.Helper()
	value, err := encode()
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	return value
}

// The standing count counts standing records alone: two standing records, an ended record, a
// deleted record's tombstone, a record with no copy in envoy_fanout, a held key and the bucket's own
// keys (fanout-fence, reconcile-gen, fanout-identity and ends-identity) are stored before the owner
// starts. From its start MarkStats names the two standing marks, each with its marked_at, and no
// other; a mark the owner then applies joins them with its record's marked_at.
func TestTheStandingCountCountsStandingRecordsAlone(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	first, second, ended := w.sessionIn(t, "ses_count_first", 0), w.sessionIn(t, "ses_count_second", 0), w.sessionIn(t, "ses_count_ended", 0)
	deleted, recordOnly, held := w.sessionIn(t, "ses_count_deleted", 0), w.sessionIn(t, "ses_count_record_only", 0), w.sessionIn(t, "ses_count_held", 0)
	applied := w.sessionIn(t, "ses_count_applied", 0)
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	standing := func(at time.Time) native.MarkRecord {
		rec := w.standingOf(1)
		rec.MarkedAt = at
		return rec
	}
	w.plantRecord(t, first, standing(t0))
	w.plantRecord(t, second, standing(t0.Add(time.Hour)))
	endedRecord := standing(t0.Add(2 * time.Hour))
	endedRecord.Ended = &native.MarkEnded{Case: native.MarkEndCaseA, N: 1, Applied: native.MarkPosition{StreamID: w.notifications, Seq: 2}, At: t0.Add(3 * time.Hour), Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}}
	endedRecord.Version = 2
	w.plantRecord(t, ended, endedRecord)
	w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+deleted, encodedOrFatal(t, "a tombstone", func() ([]byte, error) {
		return native.EncodeMarkCopy(native.MarkCopy{Tombstone: &native.MarkTombstone{
			Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 1,
			DeletedAt: t0.Add(4 * time.Hour), Version: 3, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
		}})
	}))
	w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+recordOnly, encodedOrFatal(t, "a record", func() ([]byte, error) {
		return native.EncodeMarkRecord(standing(t0.Add(5 * time.Hour)))
	}))
	w.put(t, native.MarksBucket, native.HeldKeyPrefix+held, encodedOrFatal(t, "a held key", func() ([]byte, error) {
		return native.EncodeHeld(native.Held{HeldAt: t0})
	}))
	w.put(t, native.MarksBucket, native.FanoutFenceKey, encodedOrFatal(t, "fanout-fence", func() ([]byte, error) {
		return native.EncodeFanoutFence(native.FanoutFence{Partition: 0, PutAt: t0})
	}))
	w.put(t, native.MarksBucket, native.ReconcileGenKey, encodedOrFatal(t, "reconcile-gen", func() ([]byte, error) {
		return native.EncodeReconcileGen(native.ReconcileGen{Generation: 1})
	}))
	w.put(t, native.MarksBucket, native.FanoutIdentityKey, encodedOrFatal(t, "fanout-identity", func() ([]byte, error) {
		return native.EncodeIdentityRecord(native.IdentityRecord{StreamID: w.streamIdentity(t, "KV_"+native.FanoutBucket)})
	}))
	c := w.owned(t, applied, ctxN(1), 1)
	p := w.startMarked(t, w.marksConfig("fanout-a", marksOn()))

	want := []scan.StandingMark{{Session: first, MarkedAt: t0}, {Session: second, MarkedAt: t0.Add(time.Hour)}}
	requireStanding(t, "from the owner's start", p.MarkStats(), want)

	w.awaitRegistered(t, c)
	id, _ := w.mark(t, applied, 1, 1)
	if answer := w.awaitAnswer(t, applied, id); answer.Applied == nil {
		t.Fatalf("the mark of %s is answered %+v, want applied", applied, answer)
	}
	rec := w.awaitRecord(t, applied, 1)
	want = append(want, scan.StandingMark{Session: applied, MarkedAt: rec.MarkedAt})
	stats := awaitWithin(t, 10*time.Second, nil, 0, "the applied mark of "+applied+" to count as standing", func() (scan.MarkStats, bool) {
		stats := p.MarkStats()
		return stats, slices.ContainsFunc(stats.Standing, func(m scan.StandingMark) bool { return m.Session == applied })
	})
	requireStanding(t, "once the owner applied a mark", stats, want)
	if stats.GuardFailing != 0 || stats.GuardLastAnswer != scan.GuardAnswered {
		t.Errorf("the start guard's series reads %d with the last answer %q, want 0 and %q", stats.GuardFailing, stats.GuardLastAnswer, scan.GuardAnswered)
	}

	t.Run("a raise's write-back counts once with the older N's marked_at, a create's counts nothing", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: 200, store: fanouttest.Options{LivenessAge: 3 * time.Second}})
		raised, created := w.sessionIn(t, "ses_count_raised", 0), w.sessionIn(t, "ses_count_created", 0)
		fanoutID := w.streamIdentity(t, "KV_"+native.FanoutBucket)
		first := w.start(t, 0, w.marksConfig("fanout-a", w.marks(t, true)), 0, nil)
		awaitGate(t, first.Partition)
		first.crash()
		earlier := native.MarkTerm{Counter: 1, StreamID: fanoutID}
		older := w.standingOf(1)
		older.MarkedAt, older.Term = t0.Add(6*time.Hour), earlier
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+raised, encodedOrFatal(t, "the older record", func() ([]byte, error) { return native.EncodeMarkRecord(older) }))
		raise := older
		raise.N, raise.MarkedAt, raise.Version = 2, t0.Add(7*time.Hour), 2
		w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+raised, encodedOrFatal(t, "the raise's copy", func() ([]byte, error) {
			return native.EncodeMarkCopy(native.MarkCopy{Record: &raise})
		}))
		create := w.standingOf(1)
		create.MarkedAt, create.Term = t0.Add(8*time.Hour), earlier
		w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+created, encodedOrFatal(t, "the create's copy", func() ([]byte, error) {
			return native.EncodeMarkCopy(native.MarkCopy{Record: &create})
		}))
		r := w.start(t, 0, w.marksConfig("fanout-b", w.marks(t, true)), 0, nil)
		testwait.Until(t, "both copies written back pending", func() ([]bool, bool) {
			var pending []bool
			for _, sid := range []string{raised, created} {
				c, ok := w.copyOf(t, sid)
				pending = append(pending, ok && c.Pending != nil)
			}
			return pending, pending[0] && pending[1]
		})
		awaitWithin(t, 10*time.Second, nil, 0, "the write-backs counted", func() (scan.MarkStats, bool) {
			stats := r.MarkStats()
			return stats, slices.ContainsFunc(stats.Standing, func(m scan.StandingMark) bool { return m.Session == raised })
		})
		requireStanding(t, "after the write-backs", r.MarkStats(), []scan.StandingMark{{Session: raised, MarkedAt: older.MarkedAt}})
	})
}

// requireStanding fails the test unless stats names exactly want's standing marks, in session order.
func requireStanding(t *testing.T, what string, stats scan.MarkStats, want []scan.StandingMark) {
	t.Helper()
	want = slices.Clone(want)
	slices.SortFunc(want, func(a, b scan.StandingMark) int { return compareStrings(a.Session, b.Session) })
	if !slices.EqualFunc(stats.Standing, want, func(a, b scan.StandingMark) bool { return a.Session == b.Session && a.MarkedAt.Equal(b.MarkedAt) }) {
		t.Errorf("%s: MarkStats names the standing marks %+v, want %+v", what, stats.Standing, want)
	}
}

// MarkStats ages each marked session's oldest unhandled copy from the owner's start: after owner A's
// checkpoint passes two marked sessions' registered contexts, owner B takes the partition over and
// counts both sessions' age reads pending, from its activation, until its age reads after the
// handled replay answer; then mail to one of them is counted from its source's stored time as B's
// clock moves two hours, its age is the maximum, and the other session, with no copy waiting,
// counts 0.
func TestMarkStatsAgeEachMarkedSessionsOldestUnhandledCopy(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	waiting, quiet := w.sessionIn(t, "ses_aged_waiting", 0), w.sessionIn(t, "ses_aged_quiet", 0)
	contexts := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{waiting, quiet} {
		w.plantRecord(t, sid, w.standingOf(1))
		contexts[sid] = w.owned(t, sid, ctxN(1), 1)
	}
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	for _, c := range contexts {
		w.awaitRegistered(t, c)
		w.awaitCheckpoint(t, 0, c.Landed())
	}
	a.stop()
	fake := clocktest.New(time.Now())
	b := w.markedOwner(t, "fanout-b", fake, 0, nil)
	activated := fake.Now()
	stats := b.MarkStats()
	if stats.AgeReadsPending != 2 || len(stats.CopyAges) != 2 {
		t.Fatalf("from the owner's start MarkStats counts %d age reads pending of the ages %+v, want both sessions' reads pending", stats.AgeReadsPending, stats.CopyAges)
	}
	for _, age := range stats.CopyAges {
		if !age.Pending || age.Age != fake.Now().Sub(activated) {
			t.Errorf("from the owner's start %s's age is %+v, want a pending read counted from the activation", age.Session, age)
		}
	}
	awaitWithin(t, 10*time.Second, fake, 10*time.Millisecond, "the age reads after the handled replay to answer", func() (scan.MarkStats, bool) {
		stats := b.MarkStats()
		return stats, stats.AgeReadsPending == 0
	})
	mail := w.directMail(t, waiting)
	w.awaitFirstCopy(t, fake, contexts[waiting])
	mailAt := w.storedAt(t, mail)
	fake.Set(fake.Now().Add(2 * time.Hour))
	var now time.Time
	stats = awaitWithin(t, 10*time.Second, fake, 10*time.Millisecond, "MarkStats to count the waiting copy from its source's stored time", func() (scan.MarkStats, bool) {
		stats := b.MarkStats()
		now = fake.Now()
		return stats, stats.OldestCopyAge == now.Sub(mailAt)
	})
	want := []protocol.CopyAge{{Session: waiting, Age: now.Sub(mailAt), Waiting: true}, {Session: quiet}}
	slices.SortFunc(want, func(a, b protocol.CopyAge) int { return compareStrings(a.Session, b.Session) })
	if !slices.Equal(stats.CopyAges, want) || stats.OldestCopyAge != now.Sub(mailAt) || stats.AgeReadsPending != 0 {
		t.Errorf("MarkStats ages the copies %+v, oldest %s, %d reads pending; want %+v, oldest %s, none pending", stats.CopyAges, stats.OldestCopyAge, stats.AgeReadsPending, want, now.Sub(mailAt))
	}
	if stats.GuardFailing != 0 || stats.GuardLastAnswer != scan.GuardAnswered {
		t.Errorf("the start guard's series reads %d with the last answer %q, want 0 and %q", stats.GuardFailing, stats.GuardLastAnswer, scan.GuardAnswered)
	}
}
