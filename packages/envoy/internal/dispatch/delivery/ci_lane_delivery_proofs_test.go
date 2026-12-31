package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// POLL's seven cases (design r8 4.5): the copy lane, which has fetched and delivered the copies
// through 10, is driven through operator purges, quiet watches and deliveries. Every observation is
// a row of its own extent, and rows may overlap. The lane counts each copy once, whoever wrote the
// first row naming it: the counter's total is ci_copy_count(ci_lane_lost(101)), and each row adds
// only the copies no earlier row names. The work ranges are one per recoverable observation, each
// read as proved where the union of the epoch's delivery proofs holds it (ci_loss_proved). With
// nothing covered, the lane holds at the latest of each copy's tightest bound: for every copy, the
// earliest gap_to of the rows that name it.
// Red on PR-α: PR-α's copy lane writes metadata prefixes and judges no delivery, so a delivery
// proves nothing, a quiet tail is a metadata prefix, and no jump is recorded (cases 3 to 7 fail).
// Mutants: the count by the sum of row lengths (case 1 counts 8; fails); the hold by the latest
// gap_to of every row (case 1 holds at t3; fails); a proof that cuts or merges a stored row (the rows
// differ; fails).
func TestPollsSevenCasesCountEachCopyOnceAndHoldAtEachCopysTightestBound(t *testing.T) {
	t.Parallel()
	// A step writes an operator's row first..last as ci-purge does (purge), or watches the stream:
	// quiet, with first as the stream's first sequence, or delivering the copy seq, at the next
	// consumer sequence or one past it (skip, an unattributable jump), under the stream's whole
	// subject space or a narrower filter (narrow).
	type step struct {
		purge, skip, narrow bool
		first, last, seq    uint64
	}
	purge := func(first, last uint64) step { return step{purge: true, first: first, last: last} }
	quiet := func(first uint64) step { return step{first: first} }
	deliver := func(seq uint64) step { return step{seq: seq} }
	jump := func(seq uint64) step { return step{seq: seq, skip: true} }
	narrow := func(seq uint64) step { return step{seq: seq, narrow: true} }
	for _, tc := range []struct {
		name  string
		steps []step
		// rows is each row of the epoch in insertion order, first..last, o for an operator's row
		// and p for a delivery proof, with the copies it adds; copies is the counter's total; work
		// is each work range, p where ci_loss_proved holds it; hold is the step k whose time t_k
		// the lane holds at.
		rows   string
		copies int64
		work   string
		hold   int
	}{
		{"1 two purges, then a quiet watch past both", []step{purge(11, 12), purge(13, 14), quiet(15)},
			"11..12o +2, 13..14o +2, 11..14 +0", 4, "11..14", 2},
		{"2 a purge, then a copy past it expires", []step{purge(11, 13), quiet(15)},
			"11..13o +3, 11..14 +1", 4, "11..14", 2},
		{"3 a quiet watch to 13, then a proof of 11..14", []step{deliver(10), quiet(14), deliver(15)},
			"11..13 +3, 11..14p +1", 4, "11..13p 11..14p", 3},
		{"4 a proof inside a tail recorded unproved", []step{deliver(10), quiet(15), deliver(13)},
			"11..14 +4, 11..12p +0", 4, "11..12p 11..14", 2},
		{"5 control: a purge below a retained copy, then its delivery", []step{deliver(10), purge(11, 12), deliver(13)},
			"11..12o +2, 11..12p +0", 2, "11..12p", 2},
		{"6 an unattributable jump over a purge and a lost copy past it", []step{deliver(10), purge(11, 12), jump(15)},
			"11..12o +2, 11..14 +2", 4, "11..14", 3},
		{"7 a narrowed filter over a purge and a lost copy past it", []step{deliver(10), purge(11, 12), narrow(14)},
			"11..12o +2, 11..13 +1", 3, "11..13", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 101, consumerCreated: 101,
				metadataOnly: true, proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 10, ackFloor: 10})
			var counted uint64
			watch := func(at time.Time) {
				t.Helper()
				_, fresh := l.watch(at, time.Time{})
				copies, _ := countedAdds(fresh)
				counted += copies
			}
			watch(now)
			consumerSeq := uint64(10)
			stepAt := func(k int) time.Time { return now.Add(time.Duration(k) * time.Minute) }
			for i, s := range tc.steps {
				at := stepAt(i + 1)
				if s.purge {
					l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured, reason)
						values (101, $1, $2, $3, $4, $4, true, false, 'operator_purge')`, int64(s.first), int64(s.last), now, at)
					continue
				}
				l.reading.quiet, l.reading.deliveries, l.reading.filterCovers = s.seq == 0, nil, !s.narrow
				if s.seq == 0 {
					l.reading.firstSeq, l.reading.lastSeq = s.first, s.first-1
				} else {
					consumerSeq++
					if s.skip {
						consumerSeq++
					}
					l.reading.lastSeq = max(l.reading.lastSeq, s.seq)
					l.reading.deliveries = []ciDelivery{{seq: s.seq, consumerSeq: consumerSeq, published: at}}
				}
				watch(at)
			}
			var rows, work string
			var lost int64
			if err := l.pool.QueryRow(t.Context(), `select
				(select coalesce(string_agg(g.first_seq || '..' || g.last_seq || case when g.operator_purge then 'o' else '' end
					|| case when g.durable_proved then 'p' else '' end || ' +'
					|| ci_copy_count(ci_gap_copies(g.unmeasured, g.first_seq, g.last_seq) - coalesce((
						select range_agg(int8range(o.first_seq, o.last_seq, '[]')) from ci_event_gaps o
						where o.stream_epoch = g.stream_epoch and o.id < g.id and not o.unmeasured and o.first_seq <= o.last_seq), '{}')),
					', ' order by g.id), '') from ci_event_gaps g where g.stream_epoch = 101),
				(select coalesce(string_agg(first_seq || '..' || last_seq
					|| case when ci_loss_proved(stream_epoch, first_seq, last_seq) then 'p' else '' end,
					' ' order by first_seq, last_seq), '') from ci_loss_recovery where stream_epoch = 101),
				ci_copy_count(ci_lane_lost(101))`).Scan(&rows, &work, &lost); err != nil {
				t.Fatal(err)
			}
			if rows != tc.rows {
				t.Errorf("the rows in insertion order are %q, want %q", rows, tc.rows)
			}
			if int64(counted) != lost || lost != tc.copies {
				t.Errorf("the lane counted %d copies and the epoch's possible loss holds %d, want %d each: every copy a row names, once",
					counted, lost, tc.copies)
			}
			if work != tc.work {
				t.Errorf("the work ranges are %q, want %q", work, tc.work)
			}
			if end := l.hold(); end == nil || !end.Equal(stepAt(tc.hold)) {
				t.Errorf("with nothing covered the lane hold is %v, want t%d %s, the latest of each copy's tightest bound",
					end, tc.hold, stepAt(tc.hold))
			}
		})
	}
}

// The age alarm an older writer of the copy lane recorded (design r8 4.6, the delivery version)
// knows only that the copy at its anchor waited past MaxAge, so it counts no copy and one
// unknown-extent event, and a later row never changes it. It is released only when covered work
// holds its anchor and a durable proof of its epoch names it; here the proof is a delivery the copy
// durable made, judged by this release's watch: copy 5, then copy 9 at the next consumer sequence,
// proves 6..8 lost. A proof past the anchor, coverage alone, an operator row with no reason and an
// older writer's metadata prefix each leave the alarm holding the lane at its end.
// Red on PR-α: PR-α's watch judges no delivery, so cases 1 to 3 write no proof (the control on
// ci_loss_proved fails).
// Mutants: an alarm located by any measured row (cases 5 and 6 release; fail); a metadata prefix
// that locates (case 6 releases; fails); an anchored alarm never released (cases 1 and 2 hold;
// fail); the anchor counted as a lost copy (the alarm adds a copy; every case fails).
func TestAnAgeAlarmIsReleasedOnlyByACoveredDeliveryProofOfItsAnchor(t *testing.T) {
	t.Parallel()
	type later struct {
		kind        string
		first, last uint64
		copies      uint64
	}
	for _, tc := range []struct {
		name         string
		rows         []later
		cover        [2]uint64
		proved, held bool
	}{
		{"1 a proof from the anchor: copy 5 delivered, then 9", []later{{"proof", 6, 8, 3}}, [2]uint64{6, 8}, true, false},
		{"2 an operator row counted first, then the proof", []later{{"operator", 6, 8, 3}, {"proof", 6, 8, 0}}, [2]uint64{6, 8}, true, false},
		{"3 a proof past the anchor: copy 7 delivered, then 9", []later{{"proof", 8, 8, 1}}, [2]uint64{8, 8}, true, true},
		{"4 control: coverage of 6..8 and no locating row", nil, [2]uint64{6, 8}, false, true},
		{"5 conservative control: an operator row with no reason", []later{{"operator without reason", 6, 8, 3}}, [2]uint64{6, 8}, false, true},
		{"6 negative control: an older writer's metadata prefix", []later{{"metadata", 6, 8, 3}}, [2]uint64{6, 8}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			// The first two watches are an older writer's: its reading does not prove loss, so it
			// records the age alarm (and, in case 6, the metadata prefix).
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
				filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 9, ackFloor: 5, maxAge: time.Hour})
			l.watch(base, time.Time{})
			l.reading.quiet = false
			stall := base.Add(2 * time.Hour)
			alarmEnd := stall.Add(-time.Hour)
			_, counted := l.watch(stall, time.Time{})
			if copies, unknown := countedAdds(counted); copies != 0 || unknown != 1 {
				t.Errorf("the age alarm added %d copies and %d unknown-extent events, want 0 and 1", copies, unknown)
			}
			alarm := l.alarm()
			if end := l.hold(); alarm == "" || end == nil || !end.Equal(alarmEnd) {
				t.Fatalf("control: after the age alarm %q the lane hold is %v, want the alarm's end %s", alarm, end, alarmEnd)
			}
			at := stall
			for _, row := range tc.rows {
				at = at.Add(time.Minute)
				l.reading.proveLoss, l.reading.deliveries = true, nil
				switch row.kind {
				case "proof":
					// The durable delivers the copies from the fetched 5 to first-1, then copy last+1 at
					// the next consumer sequence: the first delivery is the fetched copy, so it starts
					// the chain and jumps nothing.
					for seq := uint64(5); seq < row.first; seq++ {
						l.reading.deliveries = append(l.reading.deliveries, ciDelivery{seq: seq, consumerSeq: seq, published: base})
					}
					l.reading.deliveries = append(l.reading.deliveries, ciDelivery{seq: row.last + 1, consumerSeq: row.first, published: at})
				case "operator":
					l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured, operator_purge, reason)
						values (1, $1, $2, $3, $4, $4, false, true, 'operator_purge')`, int64(row.first), int64(row.last), base, at)
				case "operator without reason":
					l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured, operator_purge)
						values (1, $1, $2, $3, $4, $4, false, true)`, int64(row.first), int64(row.last), base, at)
				case "metadata":
					l.reading.proveLoss = false
					l.reading.firstSeq = row.last + 1
				}
				_, counted := l.watch(at, time.Time{})
				if copies, unknown := countedAdds(counted); copies != row.copies || unknown != 0 {
					t.Errorf("the %s row %d..%d added %d copies and %d unknown-extent events, want %d and 0",
						row.kind, row.first, row.last, copies, unknown, row.copies)
				}
			}
			var proved bool
			if err := l.pool.QueryRow(t.Context(), `select ci_loss_proved(1, $1, $2)`, int64(tc.cover[0]), int64(tc.cover[1])).Scan(&proved); err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.proved && !proved:
				t.Fatalf("control: the delivery does not prove %d..%d (ci_loss_proved)", tc.cover[0], tc.cover[1])
			case !tc.proved && proved:
				t.Errorf("with no delivery proof %d..%d reads as proved (ci_loss_proved)", tc.cover[0], tc.cover[1])
			}
			l.cover(1, tc.cover[0], tc.cover[1], base, at.Add(time.Minute))
			end := l.hold()
			switch {
			case !tc.held && end != nil:
				t.Errorf("under coverage of %d..%d, which a proof of the anchor 6 names, the lane hold is %s; want none",
					tc.cover[0], tc.cover[1], end)
			case tc.held && (end == nil || !end.Equal(alarmEnd)):
				t.Errorf("under coverage of %d..%d, with no proof naming the anchor 6, the lane hold is %v; want the alarm's end %s",
					tc.cover[0], tc.cover[1], end, alarmEnd)
			}
			if got := l.alarm(); got != alarm {
				t.Errorf("a later row changed the alarm's row from %q to %q", alarm, got)
			}
		})
	}
}

// An older writer and a current writer record age alarms anchored at 6 with different cutoffs.
// A replacement durable that can deliver from the stream's first copy has applied through 5.
// Its watch records the guarded span 6..30, and its first delivery, copy 9 at consumer
// sequence 1, proves copies 6..8 lost. Coverage of 6..8 releases the current alarm but
// keeps the guarded span. After coverage of 6..30, only the older alarm holds the lane.
// Red on PR-α: PR-α's watch judges no delivery, so no proof of 6..8 exists (the controls fail).
// Mutant: a replacement row shortened to 6..6 releases the guarded span too early.
func TestAReplacementOverAnAnchoredAlarmHoldsTheLaneUntilItsSpanIsCovered(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
		proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
	l.watch(base, time.Time{})
	published5 := base.Add(-time.Minute)
	l.apply(5, published5)
	legacyAlarmEnd := base.Add(time.Hour)
	currentAlarmEnd := legacyAlarmEnd.Add(30 * time.Minute)
	l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, counted_at, unmeasured, unapplied_from, reason)
		values (1, 6, 6, $1, $2, $2, true, 6, null),
		       (1, 6, 6, $1, $3, $3, true, 6, 'oldest_uncommitted')`, base, legacyAlarmEnd, currentAlarmEnd)

	replacedAt := base.Add(2 * time.Hour)
	spanEnd := replacedAt.Add(time.Second)
	l.reading.consumerCreated, l.reading.startsAtFirst, l.reading.quiet, l.reading.lastSeq = 8, true, false, 30
	_, counted := l.watch(replacedAt, spanEnd)
	if copies, unknown := countedAdds(counted); copies != 0 || unknown != 1 {
		t.Errorf("the replaced durable's watch added %d copies and %d unknown-extent events, want 0 and 1", copies, unknown)
	}
	p9 := base.Add(3 * time.Hour)
	l.reading.deliveries = []ciDelivery{{seq: 9, consumerSeq: 1, published: p9}}
	_, counted = l.watch(p9, time.Time{})
	if copies, unknown := countedAdds(counted); copies != 3 || unknown != 0 {
		t.Errorf("the replacement's first delivery added %d copies and %d unknown-extent events, want 3 and 0 (the anchor counted none)",
			copies, unknown)
	}
	var proved bool
	var provedCopies string
	if err := l.pool.QueryRow(t.Context(), `select ci_loss_proved(1, 6, 8), ci_lane_proved(1)::text`).Scan(&proved, &provedCopies); err != nil {
		t.Fatal(err)
	}
	if !proved || provedCopies != "{[6,9)}" {
		t.Fatalf("control: ci_loss_proved(1, 6, 8) is %t and the proved copies are %s, want true and exactly 6..8", proved, provedCopies)
	}
	if got := workExtents(l.work(1)); got != "6..8 6..30" {
		t.Fatalf("control: the work rows are %q, want 6..8 and 6..30, one per observation", got)
	}
	if end := l.hold(); end == nil || !end.Equal(p9) {
		t.Errorf("before any coverage the lane hold is %v, want the proof's end %s", end, p9)
	}
	l.cover(1, 6, 8, published5, p9.Add(time.Minute))
	if end := l.hold(); end == nil || !end.Equal(spanEnd) {
		t.Errorf("under coverage of 6..8 the lane hold is %v, want the guarded span 6..30's end %s: the proof releases the alarm", end, spanEnd)
	}
	l.cover(1, 6, 30, published5, p9.Add(time.Minute))
	if end := l.hold(); end == nil || !end.Equal(legacyAlarmEnd) {
		t.Errorf("under coverage of 6..8 and 6..30 the lane hold is %v, want the older alarm's end %s", end, legacyAlarmEnd)
	}
}

func TestStatusWarningWaitsForExactAbsenceAndReceiptCoverage(t *testing.T) {
	t.Parallel()
	w := newEventWindowTest(t)
	base := w.at
	cutoff := base.Add(3 * time.Minute)
	const epoch = 101
	l := laneObservationsOn(t, w.pool, bus.DispatchCICopiesPosition, ciStreamReading{
		epoch: epoch, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: true,
		firstSeq: 1, lastSeq: 5, ackFloor: 5, quiet: true,
	})
	l.watch(base, time.Time{})
	l.apply(5, base)
	w.status(w.sha, 100, "success", base.Add(time.Second))
	if unionMarked(w, w.sha) {
		t.Fatal("control: the status has a lane gap warning before any observation")
	}

	l.reading.quiet, l.reading.lastSeq = false, 8
	l.reading.deliveries = []ciDelivery{
		{seq: 5, consumerSeq: 1, published: base},
		{seq: 8, consumerSeq: 2, published: cutoff},
	}
	// The broker returned no exact absence result for either skipped copy.
	l.reading.confirmedAbsent = []uint64{}
	l.watch(cutoff, time.Time{})
	gaps := l.gaps(epoch)
	if len(gaps) != 1 || gaps[0].kind() != "6..7 delivery_gap_absence_unconfirmed" || gaps[0].proved {
		t.Fatalf("control: the watch recorded %+v, want one unresolved observation for copies 6..7", gaps)
	}
	if end := l.hold(); end == nil || !end.Equal(cutoff) || !unionMarked(w, w.sha) {
		t.Fatalf("control: the unresolved observation set the cutoff to %v and warning to %t, want cutoff %s and a warning",
			end, unionMarked(w, w.sha), cutoff)
	}

	earlier := cutoff.Add(-time.Minute)
	l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured, reason)
		values ($1, 6, 7, $2, $3, false, 'metadata_prefix')`, epoch, base, earlier)
	l.cover(epoch, 6, 7, base, cutoff.Add(time.Minute))
	requireWarning := func(label string) {
		t.Helper()
		if end := l.hold(); end == nil || !end.Equal(cutoff) || !unionMarked(w, w.sha) {
			t.Errorf("%s: lane cutoff %v and warning %t, want cutoff %s and a warning", label, end, unionMarked(w, w.sha), cutoff)
		}
	}
	requireWarning("receipt coverage with no absence proof")

	l.insertProof(epoch+1, 6, 7, base, earlier)
	l.cover(epoch+1, 6, 7, base, cutoff.Add(time.Minute))
	requireWarning("proof in another epoch")

	l.insertProof(epoch, 6, 6, base, earlier)
	requireWarning("proof of only copy 6")

	l.insertProof(epoch, 7, 7, base, earlier)
	if end := l.hold(); end != nil || unionMarked(w, w.sha) {
		t.Errorf("both copies proved absent and covered: lane cutoff %v and warning %t, want neither", end, unionMarked(w, w.sha))
	}
}

func TestOnlyAMainStyleCheckpointPrefixAuthorizesAProvedRange(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		applyBeforePrefix bool
		wantWatermark     int64
	}{
		{"checkpoint passed the hole", true, 0},
		{"checkpoint before the prefix", false, 20},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			const epoch = 101
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{
				epoch: epoch, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: true,
				firstSeq: 1, lastSeq: 15, ackFloor: 15, quiet: true,
			})
			l.watch(base, time.Time{})
			l.apply(15, base)
			l.reading.firstSeq, l.reading.lastSeq, l.reading.quiet = 15, 18, false
			l.reading.deliveries = []ciDelivery{
				{seq: 15, consumerSeq: 1, published: base},
				{seq: 18, consumerSeq: 2, published: base.Add(time.Minute)},
			}
			l.reading.confirmedAbsent = []uint64{16, 17}
			l.watch(base.Add(time.Minute), time.Time{})
			if got := workExtents(l.work(epoch)); got != "16..17" {
				t.Fatalf("control: work ranges = %q, want only the proof of 16..17", got)
			}
			if row.applyBeforePrefix {
				l.apply(18, base.Add(time.Minute))
			}
			l.reading.firstSeq, l.reading.lastSeq = 18, 20
			l.reading.deliveries, l.reading.confirmedAbsent = nil, nil
			l.watch(base.Add(2*time.Minute), time.Time{})
			var watermark int64
			err := l.pool.QueryRow(t.Context(), `select coalesce(request_retained_through, 0)
				from ci_loss_recovery where stream_epoch=$1 and first_seq=16 and last_seq=17`, epoch).Scan(&watermark)
			if err != nil || watermark != row.wantWatermark {
				t.Fatalf("proof of copies 16..17 has request watermark %d (%v), want %d", watermark, err, row.wantWatermark)
			}
		})
	}
}

// BND-1 (design r8 4.8), with this release's reading of the copy lane: a replaced durable's guarded
// span ends at the stream's second read (ruleNow), taken after the durable's, also when the reading
// proves loss from deliveries. The lane hold is ruleNow, a status of an open head known between the
// two reads is marked status_before_lane_gap, and the head's window evidence stamp stores ruleNow.
// Red on PR-α: none expected; PR-α's replacement rule is the same, and this test pins that the
// delivery reading keeps it.
// Mutant: the span's end at the first stream read (the hold and the stamp read that time and the
// status is not marked; fails).
func TestAReplacedDurablesSpanEndsAtTheStreamsSecondReadUnderADeliveryReading(t *testing.T) {
	w := newEventWindowTest(t)
	firstRead := w.at
	known := firstRead.Add(time.Second)
	secondRead := firstRead.Add(2 * time.Second)
	l := laneObservationsOn(t, w.pool, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 101, consumerCreated: 7,
		metadataOnly: true, proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
	l.watch(firstRead.Add(-time.Minute), time.Time{})
	w.status(w.sha, 100, "success", known)
	marked := func() bool {
		t.Helper()
		for _, gap := range w.head().Touching(windowStatusName) {
			if gap.Reason == cievents.GapStatusBeforeLaneGap {
				return true
			}
		}
		return false
	}
	if end := l.hold(); end != nil || marked() {
		t.Fatalf("control: before the replacement the lane hold is %v and the status marked %t, want neither", end, marked())
	}
	l.reading.consumerCreated, l.reading.startsAtFirst, l.reading.quiet, l.reading.lastSeq = 8, true, false, 30
	l.watch(firstRead, secondRead)
	if end := l.hold(); end == nil || !end.Equal(secondRead) {
		t.Errorf("the lane hold is %v, want the stream's second read %s", end, secondRead)
	}
	if !marked() {
		t.Errorf("the status known at %s, before the span's end %s, is not marked %s", known, secondRead, cievents.GapStatusBeforeLaneGap)
	}
	var stamped *time.Time
	if err := w.pool.QueryRow(w.ctx, `select gap_to from ci_window_evidence_stamp($1, $2)`, "acme/widgets", w.sha).Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if stamped == nil || !stamped.Equal(secondRead) {
		t.Errorf("the head's window evidence stamp stores the lane gap end %v, want %s", stamped, secondRead)
	}
}

// BND-2 (design r8 4.8, 2.8): copy 11 was handed back for a retry and copy 12 applied, so the
// position's publish time is copy 12's. A quiet watch whose stream still reports copy 11 first
// records no tail and restarts the lane's behind time. When the stream's first copy passes 12, the
// tail 11..12 starts at the handed-back copy, and its lower bound takes that copy's publish time,
// which precedes copy 12's: the receipt of copy 11 stays inside its work row's window. With no
// publish time held for the handed-back copies, the bound is the stream epoch's creation time, which
// no copy of the epoch precedes.
// Red on PR-α: PR-α's copy lane records a metadata prefix 13..12 at most, never a tail from the
// handed-back copy (no row 11..12; fails).
// Mutants: the handed-back time left out of the minimum (gap_from reads copy 12's time; fails); the
// tail started after the applied copy (the row is 13..12, so none; fails).
func TestAHandedBackTailIsBoundedByTheHandedBackCopysPublishTime(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	created := base.Add(-100 * time.Hour)
	epoch := created.UnixMicro()
	t11, t12 := base.Add(time.Minute), base.Add(2*time.Minute)
	for _, tc := range []struct {
		name       string
		handedBack time.Time
		from       time.Time
	}{
		{"the handed-back copy's publish time is held", t11, t11},
		{"no publish time is held for the handed-back copies", time.Time{}, created},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key := bus.DispatchCICopiesPosition
			l := newLaneObservations(t, key, ciStreamReading{epoch: epoch, consumerCreated: 7, metadataOnly: true,
				proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 10, ackFloor: 10})
			l.watch(base, time.Time{})
			if err := recordCIFetch(t.Context(), l.pool, key, epoch, 12, t12, t11); err != nil {
				t.Fatal(err)
			}
			l.apply(12, t12)
			stale := base.Add(10 * time.Minute)
			l.reading.lostFrom, l.reading.lostFromPublished = 11, tc.handedBack
			l.reading.firstSeq, l.reading.lastSeq = 11, 12
			l.watch(stale, time.Time{})
			if gaps := l.gaps(epoch); len(gaps) != 0 {
				t.Fatalf("control: the stale reading with copy 11 first wrote %+v, want no row", gaps)
			}
			if position, err := readCIPosition(t.Context(), l.pool, key, false); err != nil || !position.behindSince.Equal(stale) {
				t.Fatalf("control: after the quiet watch the position is %+v (%v), want its behind time %s", position, err, stale)
			}
			passed := stale.Add(time.Minute)
			l.reading.firstSeq = 13
			_, counted := l.watch(passed, time.Time{})
			gaps := l.gaps(epoch)
			if len(gaps) != 1 || gaps[0].kind() != "11..12 "+cievents.CIGapRetentionTail || !gaps[0].from.Equal(tc.from) ||
				!gaps[0].to.Equal(passed) || gaps[0].proved {
				t.Errorf("the watch wrote %+v, want one unproved row 11..12 %s from %s to %s", gaps, cievents.CIGapRetentionTail, tc.from, passed)
			}
			if copies, unknown := countedAdds(counted); copies != 2 || unknown != 0 {
				t.Errorf("the tail added %d copies and %d unknown-extent events, want 2 and 0", copies, unknown)
			}
			if work := l.work(epoch); len(work) != 1 || workExtents(work) != "11..12" || work[0].retained != 12 || !work[0].earliest.Equal(tc.from) {
				t.Errorf("the work rows are %+v, want 11..12 retained through 12 from %s", work, tc.from)
			}
		})
	}
}

// BND-4's variants of this release and ruling A (design r8 4.8, N1; POLL 19:56Z A): a replaced
// durable that delivers from the stream's first copy, with no copy past the fetched 5 (an empty
// span), seeds the replacement's start, copy 5 at consumer sequence 0. Its bound is the position's
// publish time while an apply of the epoch wrote it, else unknown, and it stays as it was seeded
// until a real delivery replaces it. The first delivery, copy 9 at consumer sequence 1, proves 6..8
// lost from that bound: with the bound unknown, the proof's gap_from is the epoch's creation time and
// its work row starts unknown with publish_bound_unknown; with it known, the row waits from the
// applied copy's time. An apply after the start was seeded does not make its bound known.
// Red on PR-α: PR-α's watch seeds no start and judges no delivery (no proof row; fails).
// Mutants: the start's bound taken from the position's flag when the pair is read, not when it was
// seeded (ruling A's case reads the apply's time and waits; fails); the stored publish time trusted
// without its provenance (the first case reads the bind's time; fails).
func TestADeliveryProofFromAReplacementsStartKeepsTheBoundItWasSeededWith(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	created := base.Add(-100 * time.Hour)
	epoch := created.UnixMicro()
	published5, bindAt, replacedAt, p9 := base.Add(-90*time.Minute), base, base.Add(10*time.Minute), base.Add(20*time.Minute)
	for _, tc := range []struct {
		name                  string
		applyBefore, applyMid bool
		unknown               bool
	}{
		{"no apply of the epoch", false, false, true},
		{"ruling A: an apply after the replacement's start was seeded", false, true, true},
		{"control: an apply before the replacement", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key := bus.DispatchCICopiesPosition
			l := newLaneObservations(t, key, ciStreamReading{epoch: epoch, consumerCreated: 7, metadataOnly: true,
				proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
			l.watch(bindAt, time.Time{})
			if tc.applyBefore {
				l.apply(5, published5)
			}
			l.reading.consumerCreated, l.reading.startsAtFirst, l.reading.quiet = 8, true, false
			l.watch(replacedAt, replacedAt.Add(time.Second))
			position, err := readCIPosition(t.Context(), l.pool, key, false)
			if err != nil || !position.deliveredKnown || position.deliveredSeq != 5 || position.deliveredConsumerSeq != 0 ||
				position.deliveredCreated != 8 || position.deliveredAtUnknown != !tc.applyBefore {
				t.Fatalf("control: after the replacement the saved pair is %+v (%v), want copy 5 at consumer sequence 0 of consumer 8, bound unknown %t",
					position, err, !tc.applyBefore)
			}
			if tc.applyMid {
				l.apply(5, published5)
				if position, err := readCIPosition(t.Context(), l.pool, key, false); err != nil || !position.publishedKnown {
					t.Fatalf("control: after the apply the position reads %+v (%v), want its publish time known", position, err)
				}
			}
			l.reading.lastSeq = 9
			l.reading.deliveries = []ciDelivery{{seq: 9, consumerSeq: 1, published: p9}}
			_, counted := l.watch(p9, time.Time{})
			wantFrom := published5
			if tc.unknown {
				wantFrom = created
			}
			var proofs []observedGap
			for _, g := range l.gaps(epoch) {
				if g.reason != nil && *g.reason == cievents.CIGapRetentionPrefix {
					proofs = append(proofs, g)
				}
			}
			if len(proofs) != 1 || proofs[0].kind() != "6..8 "+cievents.CIGapRetentionPrefix || !proofs[0].proved ||
				!proofs[0].from.Equal(wantFrom) || !proofs[0].to.Equal(p9) {
				t.Errorf("the delivery wrote the proofs %+v, want one proof 6..8 from %s to %s", proofs, wantFrom, p9)
			}
			if copies, _ := countedAdds(counted); copies != 3 {
				t.Errorf("the delivery added %d copies, want 3", copies)
			}
			work := l.work(epoch)
			switch {
			case tc.unknown:
				if len(work) != 1 || work[0].String() != "6..8 unknown" || work[0].unknown != cievents.CIPublishBoundUnknown ||
					!work[0].earliest.Equal(created) {
					t.Errorf("the work rows are %+v, want 6..8 unknown with %s from the stream's creation %s", work, cievents.CIPublishBoundUnknown, created)
				}
			default:
				if len(work) != 1 || work[0].String() != "6..8 waiting" || !work[0].earliest.Equal(published5) {
					t.Errorf("the work rows are %+v, want 6..8 waiting from the apply's %s", work, published5)
				}
			}
		})
	}
}

// BND-4's tail variant (design r8 4.8, N1): a quiet tail that does not start at a handed-back copy
// takes the position's bound, which is unknown after a bind with no apply of the epoch: its gap_from
// is the epoch's creation time and its work row starts unknown with publish_bound_unknown. The
// negative control applies copy 5 first: the tail starts from that copy's publish time and waits.
// Red on PR-α: PR-α's copy lane records the span as a metadata prefix, not a tail (the row's reason
// differs; fails).
// Mutant: the stored publish time trusted without its provenance (gap_from reads the bind's time;
// fails).
func TestAQuietTailAfterABindWithNoApplyHasAnUnknownBound(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	created := base.Add(-100 * time.Hour)
	epoch := created.UnixMicro()
	published5, bindAt, watchAt := base.Add(-90*time.Minute), base, base.Add(10*time.Minute)
	for _, tc := range []struct {
		name    string
		applied bool
	}{
		{"no apply of the epoch", false},
		{"negative control: an apply of copy 5", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: epoch, consumerCreated: 7,
				metadataOnly: true, proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 8, ackFloor: 5})
			l.watch(bindAt, time.Time{})
			wantFrom := created
			if tc.applied {
				l.apply(5, published5)
				wantFrom = published5
			}
			l.reading.firstSeq = 9
			_, counted := l.watch(watchAt, time.Time{})
			if gaps := l.gaps(epoch); len(gaps) != 1 || gaps[0].kind() != "6..8 "+cievents.CIGapRetentionTail || !gaps[0].from.Equal(wantFrom) {
				t.Errorf("the watch wrote %+v, want one row 6..8 %s from %s", gaps, cievents.CIGapRetentionTail, wantFrom)
			}
			if copies, unknown := countedAdds(counted); copies != 3 || unknown != 0 {
				t.Errorf("the tail added %d copies and %d unknown-extent events, want 3 and 0", copies, unknown)
			}
			work := l.work(epoch)
			switch {
			case !tc.applied:
				if len(work) != 1 || work[0].String() != "6..8 unknown" || work[0].unknown != cievents.CIPublishBoundUnknown ||
					!work[0].earliest.Equal(created) {
					t.Errorf("the work rows are %+v, want 6..8 unknown with %s from the stream's creation %s", work, cievents.CIPublishBoundUnknown, created)
				}
			default:
				if len(work) != 1 || work[0].String() != "6..8 waiting" || !work[0].earliest.Equal(published5) {
					t.Errorf("the work rows are %+v, want 6..8 waiting from the apply's %s", work, published5)
				}
			}
		})
	}
}

// BND-5 (design r8 4.8, N2): a delivery proof of copy 11, published at P, is judged by a watch at J,
// later than P. Its work row is observed at J, the watch's own reading, so receipt coverage that
// reaches only X, between P and J, does not cover it, and coverage that reaches J does.
// Red on PR-α: PR-α's watch judges no delivery (no work row 11..11; fails).
// Mutant: observed_at set to the proof's publish time P (covered at X; fails).
func TestADeliveryProofsWorkRowIsObservedAtTheWatchNotAtThePublishTime(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
		proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 10, ackFloor: 10})
	l.watch(base, time.Time{})
	p10 := base.Add(time.Minute)
	l.reading.quiet, l.reading.deliveries = false, []ciDelivery{{seq: 10, consumerSeq: 10, published: p10}}
	l.watch(p10, time.Time{})
	published, judged := base.Add(2*time.Minute), base.Add(time.Hour)
	l.reading.lastSeq, l.reading.deliveries = 12, []ciDelivery{{seq: 12, consumerSeq: 11, published: published}}
	l.watch(judged, time.Time{})
	work := l.work(1)
	if len(work) != 1 || workExtents(work) != "11..11" || !work[0].observed.Equal(judged) {
		t.Fatalf("the work rows are %+v, want 11..11 observed at the watch %s", work, judged)
	}
	coveredAt := func(at time.Time) bool {
		t.Helper()
		l.exec(`update ci_loss_recovery set phase = 'ready', receipt_covered_at = $1, receipt_covered_epoch = 2
			where stream_epoch = 1 and first_seq = 11 and last_seq = 11`, at)
		var covered bool
		if err := l.pool.QueryRow(t.Context(), `select ci_loss_range_covered(l) from ci_loss_recovery l
			where l.stream_epoch = 1 and l.first_seq = 11 and l.last_seq = 11`).Scan(&covered); err != nil {
			t.Fatal(err)
		}
		return covered
	}
	if x := published.Add(time.Minute); coveredAt(x) {
		t.Errorf("receipt coverage reaching %s, after the publish time %s and before the watch %s, covers 11..11", x, published, judged)
	}
	if !coveredAt(judged) {
		t.Errorf("control: receipt coverage reaching the watch's time %s does not cover 11..11", judged)
	}
}

// Ruling B (POLL 19:56Z B), with the saved delivery pair, and the fence start the plan owner asked
// for at 04:00Z (a loss is never recorded nowhere): a writer of this generation saved the pair copy
// 6 at consumer sequence 6, with the position's publish provenance. An older writer then takes the
// lane, and either rewrites the position in its same-epoch short read (fetched 5) or fetches through
// 8, knowing nothing of the pair. This generation's next watch takes the lane back. The take clears
// the publish provenance and replaces the pair with a fence start at the fetched copy, which no
// delivery follows: the first delivery after it proves nothing, and its jump from the fetched copy
// is an unattributable jump, recorded unproved with its bound unknown (gap_from the epoch's
// creation, work row unknown with publish_bound_unknown), so copies 9..11 lost while the older
// writer held the lane are recorded. The next delivery proves again. The cost of the fence is
// measured: no stream read beyond one per watch (the intake makes no GitHub call), and one delivery
// after the takeover judged against nothing. The control has no older writer: the same delivery
// follows the pair and proves 7..8.
// Red on PR-α: PR-α saves no pair and judges no delivery (no jump row and no proof; fails).
// Mutants: the take clears only the provenance (the stale pair is followed and proves 7..8; fails);
// the take clears the pair to nothing (no jump row for the lost copies 9..11; fails).
func TestARollForwardAfterAnOlderWriterRanRecordsTheFirstDeliverysJumpUnproved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		older bool
		// oldFetched is the older writer's fetch; 0 is its same-epoch short read, which rewrites the
		// position at 5.
		oldFetched  uint64
		seq, cs     uint64
		jump, proof string
		added       uint64
	}{
		{"an older writer's same-epoch short read", true, 0, 9, 7, "6..8", "", 3},
		{"an older writer fetched through 8, and copies 9..11 were lost", true, 8, 12, 20, "9..11", "", 3},
		{"control: no older writer", false, 0, 9, 7, "", "7..8", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			key := bus.DispatchCICopiesPosition
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			reads := 0
			watch := func(reading ciStreamReading) uint64 {
				t.Helper()
				_, counted, err := watchCIPosition(ctx, pool, key, func(context.Context, ciPosition) (ciStreamReading, error) {
					reads++
					return reading, nil
				}, reading.now)
				if err != nil {
					t.Fatalf("the watch at %s: %v", reading.now, err)
				}
				copies, _ := countedAdds(counted)
				return copies
			}
			rows := func(proved bool) string {
				t.Helper()
				var got string
				if err := pool.QueryRow(ctx, `select coalesce(string_agg(first_seq || '..' || last_seq, ' ' order by id), '')
					from ci_event_gaps where durable_proved = $1 and ($1 or reason = $2)`, proved, cievents.CIGapUnattributedJump).Scan(&got); err != nil {
					t.Fatal(err)
				}
				return got
			}
			r := ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: true,
				quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5, now: base}
			watch(r)
			laneWriterApply(t, ctx, pool, 5, base.Add(-time.Minute))
			r.quiet, r.lastSeq, r.now = false, 6, base.Add(time.Minute)
			r.deliveries = []ciDelivery{{seq: 6, consumerSeq: 6, published: r.now}}
			watch(r)
			if position, err := readCIPosition(ctx, pool, key, false); err != nil || !position.publishedKnown || !position.deliveredKnown ||
				position.deliveredSeq != 6 || position.deliveredConsumerSeq != 6 {
				t.Fatalf("control: the position reads %+v (%v), want its publish time known and the pair copy 6 at consumer sequence 6", position, err)
			}
			fence := uint64(5)
			if tc.older {
				if prior, err := laneWriterTake(ctx, pool, cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: 1}); err != nil ||
					prior != cievents.CILaneGeneration {
					t.Fatalf("the older writer's take found generation %d (%v), want %d", prior, err, cievents.CILaneGeneration)
				}
				oldAt := base.Add(5 * time.Minute)
				if tc.oldFetched == 0 {
					laneWriterExec(t, ctx, pool, laneWriterOldRecreation, key, int64(1), int64(5), int64(5), int64(7), oldAt, oldAt, true, false)
				} else {
					if err := recordCIFetch(ctx, pool, key, 1, tc.oldFetched, oldAt, oldAt); err != nil {
						t.Fatal(err)
					}
					fence = tc.oldFetched
				}
			}
			r.deliveries, r.lastSeq, r.now = nil, tc.seq, base.Add(10*time.Minute)
			watch(r)
			position, err := readCIPosition(ctx, pool, key, false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.older && (position.publishedKnown || !position.deliveredKnown || !position.deliveredUnchained || position.deliveredSeq != fence) {
				t.Errorf("after the roll-forward the position reads %+v, want no publish provenance and a fence start at copy %d", position, fence)
			}
			if !tc.older && (!position.publishedKnown || !position.deliveredKnown || position.deliveredUnchained || position.deliveredSeq != 6) {
				t.Fatalf("control: with no older writer the position reads %+v, want the provenance and the pair kept", position)
			}
			r.now = base.Add(11 * time.Minute)
			r.deliveries = []ciDelivery{{seq: tc.seq, consumerSeq: tc.cs, published: r.now}}
			added := watch(r)
			if jumps, proofs := rows(false), rows(true); jumps != tc.jump || proofs != tc.proof || added != tc.added {
				t.Errorf("the first delivery, copy %d at consumer sequence %d, left the unproved jumps %q and the proofs %q and added %d copies; want %q, %q and %d",
					tc.seq, tc.cs, jumps, proofs, added, tc.jump, tc.proof, tc.added)
			}
			if tc.jump != "" {
				var from time.Time
				var phase, unknown string
				if err := pool.QueryRow(ctx, `select g.gap_from, l.phase, l.unknown_reason from ci_event_gaps g
					join ci_loss_recovery l using (stream_epoch, first_seq, last_seq) where g.reason = $1`, cievents.CIGapUnattributedJump).
					Scan(&from, &phase, &unknown); err != nil {
					t.Fatalf("read the jump %s and its work row: %v", tc.jump, err)
				}
				if !from.Equal(time.UnixMicro(1)) || phase != "unknown" || unknown != cievents.CIPublishBoundUnknown {
					t.Errorf("the jump %s starts at %s with its work row %s (%q), want the epoch's creation %s and unknown (%q)",
						tc.jump, from, phase, unknown, time.UnixMicro(1), cievents.CIPublishBoundUnknown)
				}
			}
			next := tc.seq + 2
			r.lastSeq, r.now = next, base.Add(12*time.Minute)
			r.deliveries = []ciDelivery{{seq: next, consumerSeq: tc.cs + 1, published: r.now}}
			watch(r)
			wantProofs := strings.TrimSpace(tc.proof + " " + fmt.Sprintf("%d..%d", next-1, next-1))
			if got := rows(true); got != wantProofs {
				t.Errorf("the next delivery left the proofs %q, want %q: one delivery re-seeds the chain", got, wantProofs)
			}
			if reads != 5 {
				t.Errorf("five watches read the stream %d times, want 5: the fence adds no read", reads)
			}
		})
	}
}

// After a bind, and after a stream re-creation, the copy lane holds no saved pair, so its first
// delivery would be judged against nothing. The copy it fetched stands in as an unchained start
// (findDeliveredLoss): a first delivery past the copy after it jumps an unattributable span,
// recorded as a gap the durable did not prove, from the epoch's creation (no apply of the epoch
// wrote the publish time), with a work row that starts unknown, so the copies lost before that
// delivery are recorded. That delivery starts the chain: the next one, at the next consumer
// sequence, proves its own jump. The controls' first delivery is the copy after the start: no row,
// and the next delivery proves.
// Red on the first green: the first delivery is judged against nothing (no jump row; fails).
// Mutants: no start seeded (no jump row; fails); the start chained (the jump is proved; fails).
func TestTheFirstDeliveryWithNoSavedPairIsJudgedFromTheFetchedCopy(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	jump, proof := cievents.CIGapUnattributedJump, cievents.CIGapRetentionPrefix
	for _, tc := range []struct {
		name      string
		recreated bool
		first, cs uint64
		want      string
	}{
		{"a bind at the acknowledged copy 5, then copy 8", false, 8, 6, "6..7 " + jump + ", 9..9 " + proof + " proved"},
		{"control: a bind at 5, then copy 6", false, 6, 6, "7..7 " + proof + " proved"},
		{"a stream re-creation, then copy 2 at consumer sequence 1", true, 2, 1, "1..1 " + jump + ", 3..3 " + proof + " proved"},
		{"control: a stream re-creation, then copy 1", true, 1, 1, "2..2 " + proof + " proved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			created := base.Add(-100 * time.Hour)
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: created.UnixMicro(), consumerCreated: 7,
				metadataOnly: true, proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
			l.watch(base, time.Time{})
			if tc.recreated {
				created = base.Add(-time.Hour)
				l.reading.epoch, l.reading.consumerCreated, l.reading.lastSeq, l.reading.ackFloor = created.UnixMicro(), 8, 0, 0
				l.watch(base.Add(time.Minute), time.Time{})
			}
			epoch := created.UnixMicro()
			l.reading.quiet = false
			for k, d := range []ciDelivery{{seq: tc.first, consumerSeq: tc.cs}, {seq: tc.first + 2, consumerSeq: tc.cs + 1}} {
				d.published = base.Add(time.Duration(k+1) * 10 * time.Minute)
				l.reading.lastSeq, l.reading.deliveries = d.seq, []ciDelivery{d}
				l.watch(d.published, time.Time{})
			}
			var rows []string
			for _, g := range l.gaps(epoch) {
				row := g.kind()
				if g.proved {
					row += " proved"
				}
				rows = append(rows, row)
				if !g.proved && !g.from.Equal(created) {
					t.Errorf("the unproved row %s starts at %s, want the epoch's creation %s", row, g.from, created)
				}
			}
			if got := strings.Join(rows, ", "); got != tc.want {
				t.Errorf("the deliveries wrote %q, want %q", got, tc.want)
			}
			// The jump's work row ends at the copy before the first delivery; no proof's row does.
			jumped := 0
			for _, w := range l.work(epoch) {
				if w.last != int64(tc.first-1) {
					continue
				}
				jumped++
				if w.phase != "unknown" || w.unknown != cievents.CIPublishBoundUnknown {
					t.Errorf("the jump's work row is %+v, want unknown with %s", w, cievents.CIPublishBoundUnknown)
				}
			}
			if wantJump := strings.Contains(tc.want, jump); (jumped == 1) != wantJump {
				t.Errorf("%d work rows end at copy %d, want a jump's work row %t", jumped, tc.first-1, wantJump)
			}
		})
	}
}

// The quiet tail's upper bound is the stream read that found the stream's first sequence
// (reading.now, design r8 2.8), not the clock of the process that started the watch, which here is
// an hour ahead of that read.
// Red on the first green: the tail ends at the caller's clock (gap_to reads it; fails).
// Mutant: gap_to from the caller's clock (fails).
func TestAQuietTailEndsAtTheStreamReadThatFoundTheStreamsFirstSequence(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
		proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 8, ackFloor: 5})
	l.watch(base, time.Time{})
	read := base.Add(10 * time.Minute)
	l.reading.firstSeq, l.reading.now = 9, read
	reading := l.reading
	if _, _, err := watchCIPosition(t.Context(), l.pool, bus.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
		return reading, nil
	}, read.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if gaps := l.gaps(1); len(gaps) != 1 || gaps[0].kind() != "6..8 "+cievents.CIGapRetentionTail || !gaps[0].to.Equal(read) {
		t.Errorf("the watch wrote %+v, want one tail 6..8 %s to the stream read's %s", gaps, cievents.CIGapRetentionTail, read)
	}
}

// BND-2's handback (design r8 2.8) survives a watch that records another span: copy 11 was handed
// back for a retry and copy 12 applied, and a watch records a row 20..21. The copy lane forgets only
// the handed-back copies a recorded measured row of the epoch names, so copy 11 still starts the
// next tail, with its publish time; a recorded tail 11..12 then names it and it is forgotten. The
// other lanes keep their rule: every handed-back copy is forgotten once a row is recorded while the
// broker holds nothing for any reader, and none while it holds one.
// Red on the first green: any recorded row on a quiet durable forgets every handed-back copy (copy
// 11 no longer starts the tail; fails).
// Mutants: the copy lane forgets on any row (fails); the other lanes forget only named copies (the
// alarm names none; fails).
func TestACopyLaneForgetsOnlyTheHandedBackCopiesARecordedRowNames(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	handedBack := func(stream string) *CIIntake {
		c := &CIIntake{stream: stream}
		c.open.fetched(map[uint64]time.Time{11: at, 12: at.Add(time.Minute)})
		c.open.settled(11, settledHandedBack)
		c.open.settled(12, settledAcknowledged)
		return c
	}
	row := func(first, last uint64, reason string) []ciGap {
		return []ciGap{{epoch: 1, firstSeq: first, lastSeq: last, reason: reason, stored: reason}}
	}
	position := ciPosition{stored: true, epoch: 1}
	c := handedBack(cievidence.CopiesStream)
	c.forgetSettledHandbacks(ciGapFinding{position: position, gaps: row(20, 21, cievents.CIGapUnattributedJump)}, bus.CIConsumerState{})
	if quiet, lostFrom, published := c.open.quietButHandedBack(); !quiet || lostFrom != 11 || !published.Equal(at) {
		t.Errorf("after a row 20..21 the lane reads quiet %t with a tail from %d bounded at %s, want quiet with a tail from 11 at %s",
			quiet, lostFrom, published, at)
	}
	c.forgetSettledHandbacks(ciGapFinding{position: position, gaps: row(11, 12, cievents.CIGapRetentionTail)}, bus.CIConsumerState{})
	if _, lostFrom, _ := c.open.quietButHandedBack(); lostFrom != 0 {
		t.Errorf("after the tail 11..12 the lane still starts a tail at %d, want none", lostFrom)
	}
	alarm := row(5, 5, ciGapOldestUncommitted)
	other := handedBack(bus.Stream)
	other.forgetSettledHandbacks(ciGapFinding{position: position, gaps: alarm}, bus.CIConsumerState{NumAckPending: 1})
	if other.open.quiet() {
		t.Error("control: another lane forgot its handed-back copy while the broker holds a delivery")
	}
	other.forgetSettledHandbacks(ciGapFinding{position: position, gaps: alarm}, bus.CIConsumerState{})
	if !other.open.quiet() {
		t.Error("control: another lane kept its handed-back copy after a row while the broker holds nothing")
	}
}

// A span held for another reader's deliveries is filled across a handoff: the holder that found the
// jump 7..9 counted copy 7 redelivered and stopped while others were pending; the next holder, with
// nothing in memory, sees copies 8 and 9 redelivered. The row keeps the copies each holder counted
// (held_jumps), so the span is filled and nothing is recorded. The control's next holder sees only
// copy 8: the span is recorded as a gap the durable did not prove.
// Red on the first green: held_jumps keeps no delivered copies (the next holder counts 8 and 9 only
// and records 7..9; fails).
// Mutant: the stored delivered copies left out when the row is read (fails).
func TestASpanTwoHoldersEachFillPartOfRecordsNothing(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		next []ciDelivery
		want string
	}{
		{"the next holder sees copies 8 and 9", []ciDelivery{{seq: 8, consumerSeq: 10, redelivered: true}, {seq: 9, consumerSeq: 11, redelivered: true}}, ""},
		{"control: the next holder sees copy 8 only", []ciDelivery{{seq: 8, consumerSeq: 10, redelivered: true}}, "7..9 " + cievents.CIGapUnattributedJump},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
				proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
			l.watch(base, time.Time{})
			l.reading.quiet, l.reading.lastSeq = false, 10
			l.reading.deliveries = []ciDelivery{{seq: 6, consumerSeq: 6, published: base}}
			l.watch(base.Add(time.Minute), time.Time{})
			l.reading.othersPending = true
			l.reading.deliveries = []ciDelivery{{seq: 10, consumerSeq: 8, published: base.Add(2 * time.Minute)},
				{seq: 7, consumerSeq: 9, published: base, redelivered: true}}
			l.watch(base.Add(2*time.Minute), time.Time{})
			if gaps := l.gaps(1); len(gaps) != 0 {
				t.Fatalf("control: with others pending the first holder wrote %+v, want the jump 7..9 held", gaps)
			}
			l.reading.othersPending, l.reading.deliveries = false, tc.next
			l.watch(base.Add(3*time.Minute), time.Time{})
			var rows []string
			for _, g := range l.gaps(1) {
				rows = append(rows, g.kind())
			}
			if got := strings.Join(rows, ", "); got != tc.want {
				t.Errorf("the next holder wrote %q, want %q", got, tc.want)
			}
		})
	}
}

// A loss range's retained_through (the plan owner's M6 ruling): a loss the copy durable's
// deliveries proved is retained through its own last copy, since the stream no longer holds its
// copies and none can still be applied. A quiet tail and a jump are unproved: another reader may
// still hold their copies, so they are retained through the stream's last sequence at the watch, as
// a metadata prefix is, and the repair's applied gate (which passes at once where retained_through
// is last_seq) waits for the durable's acknowledgement floor or the same consumer's position. Here
// another reader acknowledged copies 9..20, so the lane's durable is quiet past a tail 6..8; its
// later deliveries jump 10..11 and prove 13..13.
// Red on the parent: every row of the delivery rule is retained through its own end (the tail and
// the jump read 8 and 11; fails).
// Mutant: a tail or a jump retained through its own end (fails).
func TestOnlyADeliveryProofIsRetainedThroughItsOwnLastCopy(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
		proveLoss: true, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
	l.watch(base, time.Time{})
	l.reading.firstSeq, l.reading.lastSeq, l.reading.ackFloor = 9, 20, 20
	l.watch(base.Add(time.Minute), time.Time{})
	l.reading.quiet = false
	for k, d := range []ciDelivery{{seq: 9, consumerSeq: 6}, {seq: 12, consumerSeq: 8}, {seq: 14, consumerSeq: 9}} {
		d.published = base.Add(time.Duration(k+2) * time.Minute)
		l.reading.deliveries = []ciDelivery{d}
		l.watch(d.published, time.Time{})
	}
	var got []string
	for _, w := range l.work(1) {
		got = append(got, fmt.Sprintf("%d..%d through %d", w.first, w.last, w.retained))
	}
	if want := "6..8 through 20, 10..11 through 20, 13..13 through 13"; strings.Join(got, ", ") != want {
		t.Errorf("the work rows are %q, want %q", strings.Join(got, ", "), want)
	}
}

// The intake's watch locks its duty hold after the hub read, and the wait is bounded by the role's
// default statement_timeout (storetest.LockWaitRoleDefault, 200 ms, set on the test's database).
// While another transaction holds the hold's row past that, the watch fails with SQLSTATE 57014
// after it read the stream and writes nothing; once the row is free, the next watch writes the
// metadata prefix and its work row.
// Red on PR-α: PR-α's watch makes no duty check, so it writes while the row is held (fails).
// Mutants: the duty check without the row lock (the held watch writes; fails); the check through
// ExecLockWait's lifted bound (the watch waits until its context ends, not 57014; fails); the check
// before the hub read (the held watch never read the stream; fails).
//
//nolint:paralleltest // it runs the watch under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheIntakesDutyCheckFailsAtTheRolesDefaultAndWritesNothing(t *testing.T) {
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	base := time.Now().UTC().Truncate(time.Second)
	laneWriterBound(t, ctx, pool, base)
	key := bus.DispatchCICopiesPosition
	intake := cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration, Holder: uuid.New(),
		HoldName: intakeHoldName(key)}
	laneWriterHold(t, ctx, pool, intake.HoldName, intake.Holder)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.SingleConnection(t, database)
	if d := storetest.StatementTimeoutIn(t, slow.Pool, "on the watch's connection"); d != storetest.LockWaitRoleDefault {
		t.Fatalf("the watch's connection starts at statement_timeout %s, want the role's default %s, or this test reads nothing", d, storetest.LockWaitRoleDefault)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select holder from duty_holds where name = $1 for update`, intake.HoldName); err != nil {
		t.Fatal(err)
	}
	watchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	read, err := laneWriterWatch(watchCtx, slow.Pool, intake, laneWriterPrefix(base.Add(time.Minute)))
	cancel()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Errorf("the watch behind a held duty hold answered %v, want SQLSTATE 57014", err)
	}
	if !read {
		t.Errorf("the watch that waited on its duty hold did not read the stream first")
	}
	if gaps, work := laneWriterRows(t, ctx, pool); gaps != 0 || work != 0 {
		t.Errorf("the failed watch left %d gap rows and %d work rows, want none", gaps, work)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := laneWriterWatch(ctx, slow.Pool, intake, laneWriterPrefix(base.Add(2*time.Minute))); err != nil {
		t.Fatalf("control: the watch after the row is free: %v", err)
	}
	if gaps, work := laneWriterRows(t, ctx, pool); gaps != 1 || work != 1 {
		t.Errorf("control: the watch after the row is free left %d gap rows and %d work rows, want the prefix 6..8 and its work row", gaps, work)
	}
}

// A copy-lane reading that proves loss from its durable's deliveries (design r8 7.2: the copy lane's
// alarm and metadata prefix off) records no metadata prefix and no age alarm: a later delivery
// proves the prefix, and a quiet tail names it. The control reads the same stream without proving
// loss, as an older writer does, and records each.
// Red on PR-α: PR-α's copy lane records both (fails).
// Mutant: the prefix or the alarm not gated on the reading (a row is written; fails).
func TestACopyLaneReadingThatProvesLossRecordsNoPrefixAndNoAlarm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		firstSeq  uint64
		maxAge    time.Duration
		proveLoss bool
		want      string
	}{
		{"a prefix 6..8", 9, 0, true, ""},
		{"control: a prefix 6..8 without proving loss", 9, 0, false, "6..8 " + cievents.CIGapMetadataPrefix},
		{"an age alarm at 6", 1, time.Hour, true, ""},
		{"control: an age alarm at 6 without proving loss", 1, time.Hour, false, "6..6 " + cievents.CIGapOldestUncommitted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
				proveLoss: tc.proveLoss, filterCovers: true, quiet: true, firstSeq: 1, lastSeq: 9, ackFloor: 5, maxAge: tc.maxAge})
			l.watch(base, time.Time{})
			l.reading.quiet, l.reading.firstSeq = false, tc.firstSeq
			l.watch(base.Add(2*time.Hour), time.Time{})
			got := ""
			for _, g := range l.gaps(1) {
				got += g.kind()
			}
			if got != tc.want {
				t.Errorf("the watch wrote the rows %q, want %q", got, tc.want)
			}
		})
	}
}
