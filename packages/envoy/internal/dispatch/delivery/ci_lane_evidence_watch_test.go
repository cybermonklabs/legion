package delivery

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// laneObservations drives one lane's watch (watchCIPosition) with readings a test builds, and reads
// back what the watch stored: its observations (ci_event_gaps), its work rows (ci_loss_recovery) and
// the lane hold (ci_lane_gap_to). The lane is activated long ago, so a covered work row can release
// a gap (ci_loss_range_covered).
type laneObservations struct {
	t       *testing.T
	pool    *store.Pool
	key     string
	reading ciStreamReading
}

func newLaneObservations(t *testing.T, key string, reading ciStreamReading) *laneObservations {
	t.Helper()
	return laneObservationsOn(t, storetest.Open(t).Pool, key, reading)
}

func laneObservationsOn(t *testing.T, pool *store.Pool, key string, reading ciStreamReading) *laneObservations {
	t.Helper()
	cieventstest.ActivateLongAgo(t, pool)
	return &laneObservations{t: t, pool: pool, key: key, reading: reading}
}

// watch runs one watch whose first stream read is at now and whose second, after the durable's, is
// at ruleNow (zero: now). It returns the watch's finding and the rows its count added.
func (l *laneObservations) watch(now, ruleNow time.Time) (ciGapFinding, []ciGap) {
	l.t.Helper()
	l.reading.now, l.reading.ruleNow = now, ruleNow
	reading := l.reading
	finding, counted, err := watchCIPosition(l.t.Context(), l.pool, l.key, func(context.Context, ciPosition) (ciStreamReading, error) {
		return reading, nil
	}, now)
	if err != nil {
		l.t.Fatalf("the watch of %s at %s: %v", l.key, now.Format(time.RFC3339), err)
	}
	return finding, counted
}

func (l *laneObservations) exec(query string, args ...any) {
	l.t.Helper()
	if _, err := l.pool.Exec(l.t.Context(), query, args...); err != nil {
		l.t.Fatalf("%v\n%s", err, query)
	}
}

// apply records the apply of the copy at seq of the reading's epoch, published at published, as the
// intake's commit does (cievents.RecordApplied), which also records the position's publish
// provenance.
func (l *laneObservations) apply(seq uint64, published time.Time) {
	l.t.Helper()
	ctx := l.t.Context()
	tx, err := l.pool.Begin(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := cievents.RecordApplied(ctx, tx, l.key, l.reading.epoch, seq, published); err != nil {
		l.t.Fatalf("apply copy %d: %v", seq, err)
	}
	if err := tx.Commit(ctx); err != nil {
		l.t.Fatal(err)
	}
}

// hold is the lane hold, ci_lane_gap_to(): nil when no gap row holds the lane.
func (l *laneObservations) hold() *time.Time {
	l.t.Helper()
	var end *time.Time
	if err := l.pool.QueryRow(l.t.Context(), `select ci_lane_gap_to()`).Scan(&end); err != nil {
		l.t.Fatal(err)
	}
	return end
}

// cover makes the work range first..last of epoch covered: ready, with the sound lower bound
// earliest, and its receipt coverage proved at coveredAt from receipt stream epoch 2. A range no
// watch captured is inserted, observed at coveredAt; a captured one keeps the time its watch
// observed it, which coveredAt must not precede. The test fails when the range does not then read
// as covered (ci_loss_range_covered), so a hold read after it is a hold under that coverage.
func (l *laneObservations) cover(epoch int64, first, last uint64, earliest, coveredAt time.Time) {
	l.t.Helper()
	l.exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
			receipt_covered_at, receipt_covered_epoch)
		values ($1, $2, $3, $3, $4, $5, 'ready', $5, 2)
		on conflict (stream_epoch, first_seq, last_seq) do update set phase = 'ready', earliest_at = excluded.earliest_at,
			unknown_reason = '', receipt_covered_at = excluded.receipt_covered_at, receipt_covered_epoch = 2`,
		epoch, int64(first), int64(last), earliest, coveredAt)
	var covered bool
	if err := l.pool.QueryRow(l.t.Context(), `select coalesce((select ci_loss_range_covered(l) from ci_loss_recovery l
		where l.stream_epoch = $1 and l.first_seq = $2 and l.last_seq = $3), false)`, epoch, int64(first), int64(last)).Scan(&covered); err != nil || !covered {
		l.t.Fatalf("control: the work range %d..%d of epoch %d does not read as covered after the cover (%v)", first, last, epoch, err)
	}
}

// insertProof inserts a fixture proof of first..last of epoch: a measured gap row whose copies the
// copy durable proved lost (durable_proved), as a producer of a later release writes one. No writer
// of this release sets durable_proved.
func (l *laneObservations) insertProof(epoch int64, first, last uint64, from, to time.Time) {
	l.t.Helper()
	l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured, reason, durable_proved)
		values ($1, $2, $3, $4, $5, false, 'retention_prefix', true)`, epoch, int64(first), int64(last), from, to)
}

// alarm describes every anchored row (an age alarm of the copy lane, unapplied_from set) as its
// columns read now, so a test can tell whether a later row changed one.
func (l *laneObservations) alarm() string {
	l.t.Helper()
	var rows string
	if err := l.pool.QueryRow(l.t.Context(), `select coalesce(string_agg(format('%s: %s..%s from %s to %s unmeasured %s anchor %s counted %s',
			id, first_seq, last_seq, gap_from, gap_to, unmeasured, unapplied_from, counted_at), '; ' order by id), '')
		from ci_event_gaps where unapplied_from is not null`).Scan(&rows); err != nil {
		l.t.Fatal(err)
	}
	return rows
}

// observedWork is one work row of ci_loss_recovery.
type observedWork struct {
	first, last, retained int64
	earliest, observed    time.Time
	phase, unknown        string
}

func (w observedWork) String() string { return fmt.Sprintf("%d..%d %s", w.first, w.last, w.phase) }

// work lists the work rows of epoch in the order of their extents.
func (l *laneObservations) work(epoch int64) []observedWork {
	l.t.Helper()
	rows, err := l.pool.Query(l.t.Context(), `select first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason
		from ci_loss_recovery where stream_epoch = $1 order by first_seq, last_seq`, epoch)
	if err != nil {
		l.t.Fatal(err)
	}
	defer rows.Close()
	var out []observedWork
	for rows.Next() {
		var w observedWork
		if err := rows.Scan(&w.first, &w.last, &w.retained, &w.earliest, &w.observed, &w.phase, &w.unknown); err != nil {
			l.t.Fatal(err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		l.t.Fatal(err)
	}
	return out
}

// workExtents names the extents of rows in their order, as "6..8 6..30".
func workExtents(rows []observedWork) string {
	extents := make([]string, 0, len(rows))
	for _, w := range rows {
		extents = append(extents, fmt.Sprintf("%d..%d", w.first, w.last))
	}
	return strings.Join(extents, " ")
}

// observedGap is one row of ci_event_gaps.
type observedGap struct {
	first, last int64
	from, to    time.Time
	unmeasured  bool
	anchor      *int64
	reason      *string
	proved      bool
}

// kind names the row's extent and stored reason, as "6..8 metadata_prefix" ("null" for no reason).
func (g observedGap) kind() string {
	reason := "null"
	if g.reason != nil {
		reason = *g.reason
	}
	return fmt.Sprintf("%d..%d %s", g.first, g.last, reason)
}

// gaps lists the gap rows of epoch in insertion order.
func (l *laneObservations) gaps(epoch int64) []observedGap {
	l.t.Helper()
	rows, err := l.pool.Query(l.t.Context(), `select first_seq, last_seq, gap_from, gap_to, unmeasured, unapplied_from, reason, durable_proved
		from ci_event_gaps where stream_epoch = $1 order by id`, epoch)
	if err != nil {
		l.t.Fatal(err)
	}
	defer rows.Close()
	var out []observedGap
	for rows.Next() {
		var g observedGap
		if err := rows.Scan(&g.first, &g.last, &g.from, &g.to, &g.unmeasured, &g.anchor, &g.reason, &g.proved); err != nil {
			l.t.Fatal(err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		l.t.Fatal(err)
	}
	return out
}

// countedAdds sums what a watch's count added: the copies its counted rows named first, and its
// counted rows of unknown extent, one unknown-extent event each. The intake adds the two to
// envoy_dispatch_ci_intake_gap_copies_total and envoy_dispatch_ci_intake_gap_unknown_extent_total.
func countedAdds(counted []ciGap) (copies uint64, unknown int) {
	for _, gap := range counted {
		copies += gap.count
		if gap.unknownExtent {
			unknown++
		}
	}
	return copies, unknown
}

// B-α (design r8 4.3): a replaced durable that delivers from the stream's first copy guards the
// copies after the fetched position through the stream's last, so its row is a guarded span 6..30
// that ends at the stream's second read; a later metadata reading records the lost prefix 6..8 as an
// observation of its own. Each gets a work row of its extent. The span counts no copy and one
// unknown-extent event, and the prefix its 3 copies. Covering 6..8 leaves the span holding the lane
// at its end; covering 6..30 too releases the span, but the anchored age alarm a #13897 build wrote
// at copy 6 still holds at its own end: a metadata prefix is no proof that the anchor's copy was
// lost (item 7), and this release writes no proof.
// Mutants: a metadata prefix that locates the anchor, r7's rule (the last hold reads none; fails); a
// guarded replacement held like an opaque row, as the base holds every replacement (the last hold
// reads the span's end; fails); one capture per watch, of the measured prefix only, as the base (no
// work row 6..30; fails).
func TestAMetadataPrefixOverAReplacedDurableReleasesItsSpanButNotTheAnchoredAlarm(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
		quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
	l.watch(base, time.Time{})
	published5 := base.Add(-time.Minute)
	l.apply(5, published5)
	alarmEnd := base.Add(time.Hour)
	l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, counted_at, unmeasured, unapplied_from)
		values (1, 6, 6, $1, $2, $2, true, 6)`, base, alarmEnd)

	replacedAt := base.Add(2 * time.Hour)
	spanEnd := replacedAt.Add(time.Second)
	l.reading.consumerCreated, l.reading.startsAtFirst, l.reading.quiet, l.reading.lastSeq = 8, true, false, 30
	_, counted := l.watch(replacedAt, spanEnd)
	if copies, unknown := countedAdds(counted); copies != 0 || unknown != 1 {
		t.Errorf("the replaced durable's watch added %d copies and %d unknown-extent events, want 0 and 1", copies, unknown)
	}
	prefixAt := base.Add(3 * time.Hour)
	l.reading.firstSeq = 9
	_, counted = l.watch(prefixAt, time.Time{})
	if copies, unknown := countedAdds(counted); copies != 3 || unknown != 0 {
		t.Errorf("the metadata prefix 6..8 added %d copies and %d unknown-extent events, want 3 and 0 (the alarm's anchor counted none)",
			copies, unknown)
	}
	if got := workExtents(l.work(1)); got != "6..8 6..30" {
		t.Fatalf("control: the work rows are %q, want 6..8 and 6..30, one per observation", got)
	}
	if end := l.hold(); end == nil || !end.Equal(prefixAt) {
		t.Errorf("before any coverage the lane hold is %v, want the prefix's end %s", end, prefixAt)
	}
	l.cover(1, 6, 8, published5, prefixAt.Add(time.Minute))
	if end := l.hold(); end == nil || !end.Equal(spanEnd) {
		t.Errorf("under coverage of 6..8 the lane hold is %v, want the guarded span 6..30's end %s", end, spanEnd)
	}
	l.cover(1, 6, 30, published5, prefixAt.Add(time.Minute))
	if end := l.hold(); end == nil || !end.Equal(alarmEnd) {
		t.Errorf("under coverage of 6..8 and 6..30 the lane hold is %v, want the anchored alarm's end %s: no proof names copy 6", end, alarmEnd)
	}
}

// R-6 (design r8 4.7, I6): each observation of the copy lane that names copies the repair can work
// gets a work row of its own extent, in the watch's transaction. A replaced durable that delivers
// from the stream's first copy, at fetched 5 with the stream holding 1..30, gets 6..30, retained
// through 30 and observed at the watch's own reading time (reading.now), as every captured work row
// is (review finding N2, which POLL accepted): the stream's second read stays only the span's
// gap_to. A metadata prefix in the same watch as the replacement is its own observation: its
// measured row 6..8 and its work row 6..8 stand beside the replacement's.
// Mutants: one capture per watch, of the measured prefix only (no 6..30; fails); the prefix skipped
// when the durable changed, as the base (no measured row 6..8 and no work row 6..8; fails); the
// guarded replacement observed at the second read, design r8's table (6..30 observed at ruleNow;
// fails).
func TestEachRecoverableObservationOfAWatchGetsAWorkRowOfItsExtent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		firstSeq uint64
		work     string
		prefix   bool
	}{
		{"a replacement at fetched 5 with the stream holding 1..30", 1, "6..30", false},
		{"a metadata prefix in the same watch as the replacement", 9, "6..8 6..30", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
				quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
			l.watch(base, time.Time{})
			published5 := base.Add(-time.Minute)
			l.apply(5, published5)
			now := base.Add(time.Hour)
			ruleNow := now.Add(time.Second)
			l.reading.consumerCreated, l.reading.startsAtFirst, l.reading.quiet = 8, true, false
			l.reading.firstSeq, l.reading.lastSeq = tc.firstSeq, 30
			l.watch(now, ruleNow)
			work := l.work(1)
			if got := workExtents(work); got != tc.work {
				t.Fatalf("the watch captured the work rows %q, want %q", got, tc.work)
			}
			for _, w := range work {
				if w.retained != 30 || w.phase != "waiting" || !w.earliest.Equal(published5) {
					t.Errorf("the work row %s is retained through %d from %s, want retained through 30, waiting from the apply's %s",
						w, w.retained, w.earliest, published5)
				}
				if !w.observed.Equal(now) {
					t.Errorf("the work row %s was observed at %s, want the watch's reading time %s, not the second read %s",
						w, w.observed, now, ruleNow)
				}
			}
			var measured int
			if err := l.pool.QueryRow(t.Context(), `select count(*) from ci_event_gaps
				where stream_epoch = 1 and not unmeasured and first_seq = 6 and last_seq = 8`).Scan(&measured); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.prefix]; measured != want {
				t.Errorf("the watch wrote %d measured rows 6..8, want %d", measured, want)
			}
		})
	}
}

// BND-1 (design r8 4.8): a replaced durable's guarded span ends at the stream's second read
// (ruleNow), taken after the durable's: a copy stored before then may be one the replacement does
// not deliver. So the lane hold is ruleNow, a status of an open head known after the first stream
// read and before the second reads status_before_lane_gap, and the head's window evidence stamp
// stores ruleNow.
// Mutant: the span's end at the first stream read, as the base (the hold and the stamp read that
// time and the status is not marked; fails).
func TestAReplacedDurablesSpanEndsAtTheStreamsSecondRead(t *testing.T) {
	w := newEventWindowTest(t)
	firstRead := w.at
	known := firstRead.Add(time.Second)
	secondRead := firstRead.Add(2 * time.Second)
	l := laneObservationsOn(t, w.pool, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 101, consumerCreated: 7,
		metadataOnly: true, quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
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
	// The stream's last copy, 30, was published between the status's time and the second read.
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

// BND-3 (design r8 4.8, item 6): the span a replaced durable guards. One that delivers from the
// stream's first copy, with no copy stored past the fetched position, guards none: its row is the
// empty span consumer_recreated 6..5, with one unknown-extent event, no work row, released at once.
// With one copy past the position its row is the singleton guarded span 6..6, with its work row,
// held until that row is covered. One that does not deliver from the stream's first copy guards
// nothing: its row is consumer_recreated_unguarded at 6, opaque, with no work row, held even under
// coverage of copy 6.
// Mutants: the empty span held (its release branch answers false; the hold reads its end; fails); the
// empty span written as the singleton 6..6 (a work row; fails); a singleton span read as empty
// (released before coverage; fails); the unguarded row stored as guarded (a work row, released under
// coverage; fails).
func TestAReplacedDurablesSpanIsEmptySingletonOrUnguarded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		startsAtFirst bool
		lastSeq       uint64
		row           string
		work          string
		held, covered bool
	}{
		{"empty: no copy stored past the fetched position", true, 5, "6..5 consumer_recreated", "", false, false},
		{"singleton: one copy stored past the fetched position", true, 6, "6..6 consumer_recreated", "6..6", true, false},
		{"unguarded: a durable that does not deliver from the stream's first copy", false, 30,
			"6..6 consumer_recreated_unguarded", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
				quiet: true, firstSeq: 1, lastSeq: 5, ackFloor: 5})
			l.watch(base, time.Time{})
			now := base.Add(time.Hour)
			ruleNow := now.Add(time.Second)
			l.reading.consumerCreated, l.reading.startsAtFirst, l.reading.quiet, l.reading.lastSeq = 8, tc.startsAtFirst, false, tc.lastSeq
			_, counted := l.watch(now, ruleNow)
			gaps := l.gaps(1)
			if len(gaps) != 1 || gaps[0].kind() != tc.row || !gaps[0].unmeasured {
				t.Errorf("the replacement wrote %+v, want one unmeasured row %s", gaps, tc.row)
			}
			if copies, unknown := countedAdds(counted); copies != 0 || unknown != 1 {
				t.Errorf("the replacement added %d copies and %d unknown-extent events, want 0 and 1", copies, unknown)
			}
			if got := workExtents(l.work(1)); got != tc.work {
				t.Errorf("the replacement captured the work rows %q, want %q", got, tc.work)
			}
			end := ruleNow
			if !tc.startsAtFirst {
				end = now
			}
			check := func(stage string, held bool) {
				t.Helper()
				got := l.hold()
				switch {
				case held && (got == nil || !got.Equal(end)):
					t.Errorf("%s the lane hold is %v, want the row's end %s", stage, got, end)
				case !held && got != nil:
					t.Errorf("%s the lane hold is %s, want none", stage, got)
				}
			}
			check("before any coverage", tc.held)
			l.cover(1, 6, 6, base, ruleNow.Add(time.Minute))
			check("under coverage of copy 6", tc.covered)
		})
	}
}

// BND-4 (design r8 4.8, N1): a stored publish time is a lower bound for the copies after the
// position only while an apply of the stored epoch wrote it. After a bind, which stores the watch's
// own time, the metadata prefix 6..8 of copies published before the bind is recorded with its bound
// unknown: gap_from is the stream epoch's creation time, and its work row starts unknown with
// publish_bound_unknown from that time, with no incomplete-window report although that time is past
// the receipt window. It still counts its 3 copies and holds the lane at its end. The negative
// control has the same positions, sequences and times and an apply of copy 5: the apply's publish
// time is the bound and the work row waits from it. A replacement before any apply and a stream
// re-creation take the same rule. A later observation of the same extent with a sound bound raises
// the work row's newest bound (ci_loss_bound), from which the repair re-arms it, and adds nothing.
// Mutants: the stored time trusted without its provenance, r7's rule (gap_from and the work row read
// the bind's time; fails); an unknown bound captured as a time (the creation time is past the
// receipt window, so the row starts receipt_window_incomplete and the watch reports it; fails); an
// apply that does not record its provenance (the control's bound is unknown; fails).
func TestAPublishTimeNoApplyWroteIsAnUnknownBound(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	created := base.Add(-100 * time.Hour)
	epoch := created.UnixMicro()
	// Copy 5 was published at published5 and copies 6..8 at base-80m, before the bind at base.
	published5, bindAt, watchAt := base.Add(-90*time.Minute), base, base.Add(10*time.Minute)
	for _, tc := range []struct {
		name        string
		observation string
		applied     bool
		row         string
		work        bool
		copies      uint64
		unknown     int
	}{
		{"a metadata prefix after a bind", "prefix", false, "6..8 metadata_prefix", true, 3, 0},
		{"negative control: a metadata prefix after an apply", "prefix", true, "6..8 metadata_prefix", true, 3, 0},
		{"a replacement before any apply", "replacement", false, "6..8 consumer_recreated", true, 0, 1},
		{"a replacement after an apply", "replacement", true, "6..8 consumer_recreated", true, 0, 1},
		{"a stream re-creation before any apply", "recreation", false, "6..6 stream_recreated", false, 0, 1},
		{"a stream re-creation after an apply", "recreation", true, "6..6 stream_recreated", false, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: epoch, consumerCreated: 7,
				metadataOnly: true, quiet: true, firstSeq: 1, lastSeq: 8, ackFloor: 5})
			l.watch(bindAt, time.Time{})
			bound := created
			if tc.applied {
				l.apply(5, published5)
				bound = published5
			}
			switch tc.observation {
			case "prefix":
				l.reading.firstSeq = 9
			case "replacement":
				l.reading.consumerCreated, l.reading.startsAtFirst = 8, true
			case "recreation":
				l.reading.epoch = epoch + 1
			}
			finding, counted := l.watch(watchAt, time.Time{})
			if gaps := l.gaps(epoch); len(gaps) != 1 || gaps[0].kind() != tc.row || !gaps[0].from.Equal(bound) {
				t.Errorf("the watch wrote %+v, want one row %s from %s", gaps, tc.row, bound)
			}
			work := l.work(epoch)
			switch {
			case !tc.work:
				if len(work) != 0 {
					t.Errorf("the opaque row has the work rows %v, want none", work)
				}
			case !tc.applied:
				if len(work) != 1 || work[0].String() != "6..8 unknown" || work[0].unknown != cievents.CIPublishBoundUnknown ||
					!work[0].earliest.Equal(created) {
					t.Errorf("the work rows are %+v, want 6..8 unknown with %s from the stream's creation %s",
						work, cievents.CIPublishBoundUnknown, created)
				}
			default:
				if len(work) != 1 || work[0].String() != "6..8 waiting" || !work[0].earliest.Equal(published5) {
					t.Errorf("the work rows are %+v, want 6..8 waiting from the apply's %s", work, published5)
				}
			}
			if len(finding.incomplete) != 0 {
				t.Errorf("the watch reports the incomplete receipt windows %+v, want none", finding.incomplete)
			}
			if copies, unknown := countedAdds(counted); copies != tc.copies || unknown != tc.unknown {
				t.Errorf("the watch added %d copies and %d unknown-extent events, want %d and %d", copies, unknown, tc.copies, tc.unknown)
			}
			if end := l.hold(); end == nil || !end.Equal(watchAt) {
				t.Errorf("the lane hold is %v, want the row's end %s", end, watchAt)
			}
			if tc.observation != "prefix" || tc.applied {
				return
			}
			l.apply(5, published5)
			if _, counted := l.watch(watchAt.Add(time.Minute), time.Time{}); len(counted) != 0 {
				t.Errorf("the prefix observed again with a sound bound counted %+v, want nothing", counted)
			}
			var newest time.Time
			if err := l.pool.QueryRow(t.Context(), `select ci_loss_bound(stream_epoch, first_seq, last_seq, earliest_at)
				from ci_loss_recovery where stream_epoch = $1 and first_seq = 6 and last_seq = 8`, epoch).Scan(&newest); err != nil {
				t.Fatal(err)
			}
			if !newest.Equal(published5) {
				t.Errorf("after the prefix is observed again from the apply's %s, the work row's newest bound is %s", published5, newest)
			}
			if end := l.hold(); end == nil || !end.Equal(watchAt) {
				t.Errorf("after the repeat the lane hold is %v, want the first observation's end %s", end, watchAt)
			}
		})
	}
}

// L-1 (design r8 4.12, I9): each lane counts and closes only its own epochs' rows. A quiet watch of
// the legacy lane counts and closes the row of its stream's epoch and leaves the row of the copy
// lane's epoch uncounted and open; a quiet watch of the copy lane does the reverse.
// Mutants: the count over every epoch, as the base's legacy lane (the other lane's row is counted;
// fails); the close over every epoch (the other lane's row is closed; fails).
func TestEachLaneCountsAndClosesOnlyItsOwnEpochs(t *testing.T) {
	t.Parallel()
	const legacyEpoch, copyEpoch int64 = 1001, 2002
	for _, tc := range []struct {
		name       string
		copy       bool
		own, other int64
	}{
		{"a legacy watch", false, legacyEpoch, copyEpoch},
		{"a copy watch", true, copyEpoch, legacyEpoch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			legacy := laneObservationsOn(t, pool, bus.DispatchCIDurable, ciStreamReading{epoch: legacyEpoch, consumerCreated: 7,
				quiet: true, firstSeq: 1, lastSeq: 10, delivered: 10})
			copies := laneObservationsOn(t, pool, bus.DispatchCICopiesPosition, ciStreamReading{epoch: copyEpoch, consumerCreated: 7,
				metadataOnly: true, quiet: true, firstSeq: 1, lastSeq: 10, ackFloor: 10})
			legacy.watch(base, time.Time{})
			copies.watch(base, time.Time{})
			for _, epoch := range []int64{legacyEpoch, copyEpoch} {
				legacy.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured)
					values ($1, 11, 14, $2, $3, false)`, epoch, base, base.Add(time.Minute))
			}
			watch := legacy
			if tc.copy {
				watch = copies
			}
			_, rows := watch.watch(base.Add(2*time.Minute), time.Time{})
			if len(rows) != 1 || rows[0].epoch != tc.own || rows[0].count != 4 {
				t.Errorf("the watch counted %+v, want only its own epoch %d's row, 4 copies", rows, tc.own)
			}
			state := func(epoch int64) (counted, closed bool) {
				t.Helper()
				if err := pool.QueryRow(t.Context(), `select counted_at is not null, closed_at is not null from ci_event_gaps
					where stream_epoch = $1`, epoch).Scan(&counted, &closed); err != nil {
					t.Fatal(err)
				}
				return counted, closed
			}
			if counted, closed := state(tc.own); !counted || !closed {
				t.Errorf("the quiet watch left its own epoch %d's row counted %t and closed %t, want both", tc.own, counted, closed)
			}
			counted, closed := state(tc.other)
			if counted {
				t.Errorf("the watch counted the row of the other lane's epoch %d", tc.other)
			}
			if closed {
				t.Errorf("the watch closed the row of the other lane's epoch %d", tc.other)
			}
		})
	}
}

// Alarm episodes (design r8 4.6, N7): an age alarm is one observation per episode, an episode being
// the alarm's onset (behindSince, its gap_from) and its anchor, compared null-safe; the guessed
// sequence after the fetched position is not part of it. On the copy lane, anchored at the copy
// durable's first unacknowledged copy, the alarm adds one unknown-extent event and no copy; a later
// watch of the same onset after a later fetched checkpoint writes no row and adds nothing; after a
// quiet watch a new onset is a new episode, +1. A fixture proof of 6..8 then counts its 3 copies and
// no event, and once 6..8 is covered the alarms of both episodes are released. The legacy lane's
// alarm has no anchor and the same episodes; a stored row with no reason and no anchor and the same
// onset is no alarm of that episode and does not suppress a new one.
// Mutants: the guessed sequence in the episode's key, r7's (the second watch writes a row and an
// event; fails); a row with no reason matching any alarm of its onset (the control's alarm is
// suppressed; fails); an anchored alarm never released (the hold stays; fails).
func TestAnAgeAlarmIsOneObservationPerEpisode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		key      string
		anchored bool
	}{
		{"copy lane, anchored", bus.DispatchCICopiesPosition, true},
		{"legacy lane, unanchored", bus.DispatchCIDurable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			reading := ciStreamReading{epoch: 1, consumerCreated: 7, quiet: true, firstSeq: 1, lastSeq: 9, maxAge: time.Hour}
			if tc.anchored {
				reading.metadataOnly, reading.ackFloor = true, 5
			} else {
				reading.delivered = 5
			}
			l := newLaneObservations(t, tc.key, reading)
			l.watch(base, time.Time{})
			events := func(step string, counted []ciGap, want int) {
				t.Helper()
				if copies, unknown := countedAdds(counted); copies != 0 || unknown != want {
					t.Errorf("%s added %d copies and %d unknown-extent events, want 0 and %d", step, copies, unknown, want)
				}
			}
			l.reading.quiet = false
			first := base.Add(2 * time.Hour)
			_, counted := l.watch(first, time.Time{})
			events("the first watch past MaxAge", counted, 1)
			if err := recordCIFetch(t.Context(), l.pool, tc.key, 1, 7, first, first); err != nil {
				t.Fatalf("record a later fetched checkpoint: %v", err)
			}
			_, counted = l.watch(first.Add(time.Minute), time.Time{})
			events("a watch of the same onset after a later fetched checkpoint", counted, 0)
			l.reading.quiet = true
			quietAt := first.Add(2 * time.Minute)
			_, counted = l.watch(quietAt, time.Time{})
			events("the quiet watch", counted, 0)
			l.reading.quiet = false
			second := quietAt.Add(2 * time.Hour)
			_, counted = l.watch(second, time.Time{})
			events("the first watch past MaxAge of a new onset", counted, 1)
			var alarms, anchored int
			if err := l.pool.QueryRow(t.Context(), `select count(*), count(*) filter (where unapplied_from = 6) from ci_event_gaps
				where reason = 'oldest_uncommitted'`).Scan(&alarms, &anchored); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 2, false: 0}[tc.anchored]; alarms != 2 || anchored != want {
				t.Errorf("the two episodes stored %d alarm rows, %d anchored at copy 6; want 2 rows, %d anchored", alarms, anchored, want)
			}
			if tc.anchored {
				proofAt := second.Add(time.Minute)
				l.insertProof(1, 6, 8, base, proofAt)
				_, counted = l.watch(proofAt.Add(time.Minute), time.Time{})
				if copies, unknown := countedAdds(counted); copies != 3 || unknown != 0 || len(counted) != 1 || !counted[0].proved {
					t.Errorf("the proof 6..8 counted %+v (%d copies, %d unknown-extent events), want one proved row of 3 copies", counted, copies, unknown)
				}
				if end := l.hold(); end == nil {
					t.Fatal("control: before coverage nothing holds the lane, want the alarms and the proof")
				}
				l.cover(1, 6, 8, base, proofAt.Add(2*time.Minute))
				if end := l.hold(); end != nil {
					t.Errorf("under coverage of the proof 6..8, which names both alarms' anchor 6, the lane hold is %s; want none", end)
				}
				return
			}
			l.reading.quiet = true
			onset := second.Add(time.Minute)
			_, counted = l.watch(onset, time.Time{})
			events("the second quiet watch", counted, 0)
			l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, counted_at) values (1, 8, 8, $1, $1, $1)`, onset)
			l.reading.quiet = false
			_, counted = l.watch(onset.Add(2*time.Hour), time.Time{})
			events("the alarm of an onset a stored row with no reason and no anchor shares", counted, 1)
		})
	}
}

// Retained copy, false metadata (design r8 4.6, N7): a metadata reading can name copies that were not
// lost, as a stale leader's reading of a stream whose first copy moved. Its prefix 6..8 counts 3
// copies of possible loss and proves none (ci_lane_proved stays empty), so the age alarm anchored at
// copy 6, which the intake then delivers and applies, still holds the lane at its own end once 6..8
// is covered: no proof names the anchor.
// Mutants: a metadata prefix that locates the anchor, r7's rule (released; fails); an alarm located
// by any measured row (released; fails).
func TestAMetadataPrefixOfARetainedCopyDoesNotReleaseItsAlarm(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newLaneObservations(t, bus.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
		quiet: true, firstSeq: 1, lastSeq: 9, ackFloor: 5, maxAge: time.Hour})
	l.watch(base, time.Time{})
	l.reading.quiet = false
	stall := base.Add(2 * time.Hour)
	alarmEnd := stall.Add(-time.Hour)
	_, counted := l.watch(stall, time.Time{})
	if copies, unknown := countedAdds(counted); copies != 0 || unknown != 1 {
		t.Errorf("the age alarm added %d copies and %d unknown-extent events, want 0 and 1", copies, unknown)
	}
	staleAt := stall.Add(time.Minute)
	l.reading.firstSeq = 9
	_, counted = l.watch(staleAt, time.Time{})
	if copies, unknown := countedAdds(counted); copies != 3 || unknown != 0 {
		t.Errorf("the stale metadata prefix 6..8 added %d copies and %d unknown-extent events, want 3 and 0", copies, unknown)
	}
	var unproved bool
	if err := l.pool.QueryRow(t.Context(), `select isempty(ci_lane_proved(1))`).Scan(&unproved); err != nil {
		t.Fatal(err)
	}
	if !unproved {
		t.Errorf("a metadata prefix left proved copies in ci_lane_proved(1), want none")
	}
	l.apply(6, base.Add(time.Minute))
	l.cover(1, 6, 8, base, staleAt.Add(time.Minute))
	if end := l.hold(); end == nil || !end.Equal(alarmEnd) {
		t.Errorf("under coverage of the metadata prefix 6..8 the lane hold is %v, want the alarm's end %s: no proof names copy 6", end, alarmEnd)
	}
}
