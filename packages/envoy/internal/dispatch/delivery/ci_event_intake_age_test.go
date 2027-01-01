package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCIGapWatchUsesStoredOldestBeforeAdvancing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedSeq: 10,
		lastAppliedPublishedAt: now.Add(-time.Hour), consumerCreated: 7, behindSince: now.Add(-2 * time.Hour)}
	reading := ciStreamReading{epoch: 1, lastSeq: 10, consumerCreated: 7, now: now,
		maxAge: time.Hour, oldest: now.Add(-time.Minute), oldestFound: true}
	got := findCIGaps(stored, reading, now)
	if len(got.gaps) != 1 || !got.gaps[0].from.Equal(stored.behindSince) || !got.gaps[0].to.Equal(now.Add(-time.Hour)) {
		t.Fatalf("gaps = %+v, want one from stored oldest to the expiry boundary", got.gaps)
	}
	if !got.position.behindSince.Equal(reading.oldest) {
		t.Fatalf("behind_since = %s, want oldest pending %s", got.position.behindSince, reading.oldest)
	}
}

func TestCIGapWatchKeepsOldestWhenPendingMessagesAreMissing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, consumerCreated: 7, behindSince: now.Add(-time.Minute)}
	reading := ciStreamReading{epoch: 1, lastSeq: 10, consumerCreated: 7, now: now, maxAge: time.Hour}
	got := findCIGaps(stored, reading, now)
	if len(got.gaps) != 0 || !got.position.behindSince.Equal(stored.behindSince) {
		t.Fatalf("finding = %+v, want no gap and the stored oldest time", got)
	}
	reading.quiet = true
	got = findCIGaps(stored, reading, now)
	if !got.position.behindSince.Equal(now) {
		t.Fatalf("quiet behind_since = %s, want %s", got.position.behindSince, now)
	}
}

func TestAGapWatchRecordsNoGapForAMessageNotYetPastMaxAge(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 1, lastSeq: 10, consumerCreated: 7, now: now,
		maxAge: time.Hour, oldest: now.Add(-time.Hour + 2*time.Second), oldestFound: true}
	young := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedSeq: 10, consumerCreated: 7,
		lastAppliedPublishedAt: now.Add(-time.Hour), behindSince: now.Add(-time.Hour + 2*time.Second)}
	if got := findCIGaps(young, reading, now); len(got.gaps) != 0 {
		t.Fatalf("a message 2 s short of MaxAge records gaps %+v, want none", got.gaps)
	}
	old := young
	old.behindSince = now.Add(-time.Hour - time.Second)
	got := findCIGaps(old, reading, now)
	if len(got.gaps) != 1 || got.gaps[0].from.After(got.gaps[0].to) {
		t.Fatalf("a message 1 s past MaxAge records gaps %+v, want one whose from is not after its to", got.gaps)
	}
}

// A replacement durable that does not deliver from the stream's first copy records a gap
// of unknown extent. Only a publish time written by an apply of the same epoch bounds it.
func TestCIGapWatchRecordsConsumerRecreation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedPublishedAt: now.Add(-time.Minute), consumerCreated: 7,
		behindSince: now.Add(-5 * time.Minute), publishedKnown: true}
	reading := ciStreamReading{epoch: 1, lastSeq: 20, consumerCreated: 8, now: now, maxAge: time.Hour}
	got := findCIGaps(stored, reading, now)
	if len(got.gaps) != 1 || got.gaps[0].firstSeq != 11 || got.gaps[0].lastSeq != 11 ||
		got.gaps[0].storedReason() != cievents.CIGapConsumerRecreatedUnguarded || got.gaps[0].measured() || got.position.consumerCreated != 8 {
		t.Fatalf("finding = %+v, want one unguarded gap of unknown extent at sequence 11 and the new consumer creation time", got)
	}
	if !got.gaps[0].from.Equal(stored.behindSince) || got.gaps[0].boundUnknown {
		t.Errorf("gap from %s (bound unknown %t), want the oldest uncommitted message's time %s", got.gaps[0].from,
			got.gaps[0].boundUnknown, stored.behindSince)
	}
	stored.publishedKnown = false
	got = findCIGaps(stored, reading, now)
	if len(got.gaps) != 1 || !got.gaps[0].from.Equal(time.UnixMicro(stored.epoch)) || !got.gaps[0].boundUnknown {
		t.Errorf("with a publish time no apply wrote, finding = %+v, want one gap from the epoch's creation time %s, bound unknown",
			got, time.UnixMicro(stored.epoch))
	}
}

func TestCIGapEpisodesCloseOnlyAtQuietChecks(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 1, consumerCreated: 7, now: base, maxAge: time.Hour, quiet: true}
	check := func(at time.Time, quiet bool) []ciGap {
		t.Helper()
		reading.now, reading.quiet = at, quiet
		_, fresh, err := watchCIPosition(t.Context(), pool, ciRigPositionKey, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, at)
		if err != nil {
			t.Fatal(err)
		}
		return fresh
	}
	if fresh := check(base, true); len(fresh) != 0 {
		t.Fatalf("first check recorded %+v", fresh)
	}
	first := base.Add(2 * time.Hour)
	if fresh := check(first, false); len(fresh) != 1 {
		t.Fatalf("first gap recorded %+v, want one", fresh)
	}
	if fresh := check(first.Add(time.Minute), false); len(fresh) != 0 {
		t.Fatalf("same episode recorded %+v, want no new gap", fresh)
	}
	quiet := first.Add(2 * time.Minute)
	if fresh := check(quiet, true); len(fresh) != 0 {
		t.Fatalf("quiet check recorded %+v, want no new gap", fresh)
	}
	if fresh := check(quiet.Add(2*time.Hour), false); len(fresh) != 1 || fresh[0].firstSeq != 1 {
		t.Fatalf("second episode recorded %+v, want one gap at the same sequence", fresh)
	}
	var rows, open int
	if err := pool.QueryRow(t.Context(), `select count(*), count(*) filter (where closed_at is null) from ci_event_gaps`).Scan(&rows, &open); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || open != 1 {
		t.Fatalf("gap rows = %d, open = %d; want two rows, one open", rows, open)
	}
}

// A gap whose extent the intake cannot measure is recorded unmeasured, so no covered loss range
// clears it (ci_lane_gap_to): a consumer or a stream re-created under it, and the age alarm
// (oldest_uncommitted), which knows only that a message waited past MaxAge and guesses the lost
// sequence. Only a prefix the stream no longer holds past the applied position records a measured
// row. Each observation is its own row and no row is extended (insert only, design r8 2.3, I1): a
// measured loss joined to an unmeasured row would never clear, an unmeasured finding joined to a
// measured row would let that row clear a loss of unknown extent, and a measured loss adjacent to
// another stays a row of its own, whose copies the union counts once (2.4).
// Mutants: a re-creation or an age alarm recorded measured (fails); a re-creation or an age alarm
// merged into an open measured row (one row; fails); a measured loss extending an adjacent measured
// row, the base's merge (5..9; fails).
func TestAGapOfUnknownExtentIsRecordedUnmeasured(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := func(gap ciGap) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		gap.count, gap.from, gap.to = 1, base, base.Add(time.Minute)
		if _, _, _, err := storeCIGaps(ctx, tx, ciGapFinding{gaps: []ciGap{gap}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(epoch int64) string {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(first_seq || '..' || last_seq || case when unmeasured then '?' else '' end,
			' ' order by first_seq, unmeasured), '') from ci_event_gaps where stream_epoch = $1`, epoch).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	store(ciGap{epoch: 1, firstSeq: 5, lastSeq: 7, reason: ciGapRetentionPrefix})
	if got := rows(1); got != "5..7" {
		t.Fatalf("a measured prefix recorded %q, want a measured row", got)
	}
	store(ciGap{epoch: 3, firstSeq: 9, lastSeq: 9, reason: ciGapOldestUncommitted})
	if got := rows(3); got != "9..9?" {
		t.Fatalf("the age alarm's guessed sequence 9 recorded %q, want an unmeasured row", got)
	}
	store(ciGap{epoch: 3, firstSeq: 9, lastSeq: 9, reason: ciGapRetentionPrefix})
	if got := rows(3); got != "9..9 9..9?" {
		t.Errorf("a measured loss at the age alarm's sequence recorded %q, want its own measured row", got)
	}
	store(ciGap{epoch: 4, firstSeq: 3, lastSeq: 5, reason: ciGapRetentionPrefix})
	store(ciGap{epoch: 4, firstSeq: 6, lastSeq: 6, reason: ciGapOldestUncommitted})
	if got := rows(4); got != "3..5 6..6?" {
		t.Errorf("an age alarm adjacent to an open measured row recorded %q, want its own unmeasured row", got)
	}
	store(ciGap{epoch: 1, firstSeq: 6, lastSeq: 6, reason: ciGapConsumerRecreated})
	if got := rows(1); got != "5..7 6..6?" {
		t.Errorf("a re-created consumer beside the open measured row recorded %q, want its own unmeasured row", got)
	}
	store(ciGap{epoch: 1, firstSeq: 8, lastSeq: 9, reason: ciGapRetentionPrefix})
	if got := rows(1); got != "5..7 6..6? 8..9" {
		t.Errorf("a measured loss adjacent to both rows recorded %q, want its own measured row", got)
	}
	store(ciGap{epoch: 2, firstSeq: 3, lastSeq: 3, reason: ciGapStreamRecreated})
	store(ciGap{epoch: 2, firstSeq: 4, lastSeq: 6, reason: ciGapRetentionPrefix})
	if got := rows(2); got != "3..3? 4..6" {
		t.Errorf("a measured loss adjacent to an open unmeasured row recorded %q, want its own measured row", got)
	}
}

// The age alarm records its gap at fetched_seq+1, but the copy it lost need not be that one, so a
// covered loss range that holds fetched_seq+1 proves nothing about the loss: the row stays
// unmeasured and the lane gap keeps its end (ci_lane_gap_to), so every status known before it
// still reads status_before_lane_gap until it is read again.
// Mutant: the age alarm's row recorded measured (the covered range at 6 clears the lane gap; fails).
func TestACoveredRangeAtTheAgeAlarmsGuessedSequenceLeavesItsLaneGap(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	cieventstest.ActivateLongAgo(t, pool)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 1, firstSeq: 1, lastSeq: 9, delivered: 5, consumerCreated: 7, maxAge: time.Hour}
	check := func(at time.Time, quiet bool) {
		t.Helper()
		reading.now, reading.quiet = at, quiet
		if _, _, err := watchCIPosition(ctx, pool, ciRigPositionKey, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, at); err != nil {
			t.Fatal(err)
		}
	}
	check(base, true)
	stall := base.Add(2 * time.Hour)
	check(stall, false)
	var first, last int64
	var unmeasured bool
	var gapTo time.Time
	if err := pool.QueryRow(ctx, `select first_seq, last_seq, unmeasured, gap_to from ci_event_gaps`).Scan(&first, &last, &unmeasured, &gapTo); err != nil {
		t.Fatal(err)
	}
	if first != 6 || last != 6 || !gapTo.Equal(stall.Add(-time.Hour)) {
		t.Fatalf("the age alarm recorded %d..%d ending %s, want 6..6 (fetched_seq+1) ending %s", first, last, gapTo, stall.Add(-time.Hour))
	}
	if _, err := pool.Exec(ctx, `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
		receipt_covered_at, receipt_covered_epoch) values (1, 6, 6, 6, $1, $2, 'ready', $2, 2)`, base, stall); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var clearedIfMeasured bool
	if _, err := tx.Exec(ctx, `update ci_event_gaps set unmeasured = false`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select ci_lane_gap_to() is null`).Scan(&clearedIfMeasured); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !clearedIfMeasured {
		t.Fatal("control: the covered range at 6 does not clear a measured row at 6")
	}
	if !unmeasured {
		t.Errorf("the age alarm recorded its guessed sequence 6 as measured, want unmeasured")
	}
	var end *time.Time
	if err := pool.QueryRow(ctx, `select ci_lane_gap_to()`).Scan(&end); err != nil {
		t.Fatal(err)
	}
	if end == nil || !end.Equal(gapTo) {
		t.Errorf("under a covered range holding the guessed sequence 6 the lane gap ends at %v, want the age alarm's end %s", end, gapTo)
	}
}

// The age alarm knows that the copy at the copy durable's first unacknowledged sequence waited past
// MaxAge, not how far the loss reaches, so its row stays unmeasured, records that sequence as its
// anchor, and counts no copy, only one unknown-extent event; a later row never changes it. It is
// released only when covered work holds its anchor and a durable proof of its epoch names it
// (design r8 4.6, item 7). The proof here is a fixture: a durable_proved row the test inserts, as a
// later release's producer writes one, since no writer of this release proves loss. A proof past the
// anchor, coverage alone, an operator row with no reason and a metadata prefix each leave the alarm
// holding the lane at its end.
// Mutants: an alarm located by any measured row (cases 5 and 6 release; fail); a metadata prefix
// that locates, r7's rule (case 6 releases; fails); an anchored alarm never released (cases 1 and 2
// hold; fail); the anchor counted as a lost copy (the alarm adds a copy; every case fails).
func TestAnAgeAlarmIsReleasedOnlyByACoveredDurableProofOfItsAnchor(t *testing.T) {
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
		{"1 a proof from the anchor", []later{{"proof", 6, 8, 3}}, [2]uint64{6, 8}, true, false},
		{"2 an operator row counted first, then the proof", []later{{"operator", 6, 8, 3}, {"proof", 6, 8, 0}}, [2]uint64{6, 8}, true, false},
		{"3 a proof past the anchor", []later{{"proof", 8, 8, 1}}, [2]uint64{8, 8}, true, true},
		{"4 control: coverage of 6..8 and no locating row", nil, [2]uint64{6, 8}, false, true},
		{"5 conservative control: an operator row with no reason", []later{{"operator without reason", 6, 8, 3}}, [2]uint64{6, 8}, false, true},
		{"6 negative control: a metadata prefix", []later{{"metadata", 6, 8, 3}}, [2]uint64{6, 8}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			l := newLaneObservations(t, envoybustest.DispatchCICopiesPosition, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true,
				quiet: true, firstSeq: 1, lastSeq: 9, ackFloor: 5, maxAge: time.Hour})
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
				switch row.kind {
				case "proof":
					l.insertProof(1, row.first, row.last, base, at)
				case "operator":
					l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured, operator_purge, reason)
						values (1, $1, $2, $3, $4, $4, false, true, 'operator_purge')`, int64(row.first), int64(row.last), base, at)
				case "operator without reason":
					l.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured, operator_purge)
						values (1, $1, $2, $3, $4, $4, false, true)`, int64(row.first), int64(row.last), base, at)
				case "metadata":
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
				t.Fatalf("control: the fixture proof does not prove %d..%d (ci_loss_proved)", tc.cover[0], tc.cover[1])
			case !tc.proved && proved:
				t.Errorf("with no durable proof %d..%d reads as proved (ci_loss_proved)", tc.cover[0], tc.cover[1])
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

// Two measured losses with a copy the intake applied between them stay two rows: a loss range of
// each covers only its own, so a merged row no covered range holds whole would keep every status
// before its end marked. A loss adjacent to or inside a stored row is a row of its own too (insert
// only, design r8 2.3, I1); the epoch's possible loss is the union of the rows' copies (ci_lane_lost,
// 2.4), which joins adjacent losses, also past the 32-bit sequence boundary, and never holds the
// applied copy.
// Mutants: measured losses merged across an applied copy (one row 101..110, and 106 in the union;
// fails); a loss extending a stored row, the base's merge (fails); the union's sequence arithmetic
// typed as integer (a loss ending at 2147483647 overflows; fails).
func TestMeasuredLossesAcrossAnAppliedCopyStaySeparate(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := func(epoch int64, first, last uint64) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		gap := ciGap{epoch: epoch, firstSeq: first, lastSeq: last, count: 1, from: base, to: base.Add(time.Minute), reason: ciGapRetentionPrefix}
		if _, _, _, err := storeCIGaps(ctx, tx, ciGapFinding{gaps: []ciGap{gap}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(epoch int64) string {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(first_seq || '..' || last_seq, ' ' order by first_seq), '')
			from ci_event_gaps where stream_epoch = $1`, epoch).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	lost := func(epoch int64) (string, int64) {
		t.Helper()
		var copies string
		var count int64
		if err := pool.QueryRow(ctx, `select ci_lane_lost($1)::text, ci_copy_count(ci_lane_lost($1))`, epoch).Scan(&copies, &count); err != nil {
			t.Fatal(err)
		}
		return copies, count
	}
	store(7, 101, 105)
	store(7, 107, 110)
	if got := rows(7); got != "101..105 107..110" {
		t.Errorf("losses 101..105 and 107..110 with copy 106 applied between them are stored as %q, want two rows", got)
	}
	store(7, 111, 112)
	store(7, 108, 109)
	if got := rows(7); got != "101..105 107..110 108..109 111..112" {
		t.Errorf("an adjacent loss 111..112 and one inside a stored row are stored as %q, want a row each", got)
	}
	if copies, count := lost(7); copies != "{[101,106),[107,113)}" || count != 11 {
		t.Errorf("the possible loss of epoch 7 is %s, %d copies; want {[101,106),[107,113)}, 11 copies, without the applied copy 106",
			copies, count)
	}
	store(8, 2147483640, 2147483647)
	store(8, 2147483648, 3000000000)
	if got := rows(8); got != "2147483640..2147483647 2147483648..3000000000" {
		t.Errorf("adjacent losses across the 32-bit sequence boundary are stored as %q, want a row each", got)
	}
	if copies, count := lost(8); copies != "{[2147483640,3000000001)}" || count != 852516361 {
		t.Errorf("the possible loss of epoch 8 is %s, %d copies; want one range 2147483640..3000000000, 852516361 copies", copies, count)
	}
}

// The intake's position for the receipt durable follows the broker's acknowledgement floor, and the
// floor moves past a receipt the intake never committed when a delivery limit drops it, a durable
// is re-created at the tail, or the stream drops it before the intake reads it. So the intake keeps
// a ledger of the receipts it commits (ci_receipt_commits) and the floor at which that ledger
// starts (ledger_from): it starts when the position is first written, when the durable is created
// again, and on the first watch of a position a build before this one wrote, with no check of the
// receipts below it. Each later floor that passes a receipt with no commit marks the position
// unproved (ack_unproved_at) until the durable is created again, whether or not the stream still
// retains that receipt: a receipt a purge or the retention removed before the intake read it is the
// one case the ledger has to report. A floor that passes only committed receipts proves nothing
// wrong.
// Mutants: the floor trusted without the commits (the dropped receipt 6 leaves the floor proved;
// fails); receipts gone from the stream left out of the check (the purged receipts 9 and 10 leave
// the floor proved; fails); a re-created durable keeping the mark or the old ledger start (fails);
// a position from an earlier build checked against an empty ledger (it is marked unproved; fails).
func TestAReceiptFloorPastAnUncommittedReceiptIsUnproved(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 900, consumerCreated: 41, firstSeq: 1, lastSeq: 20, ackFloor: 2, now: now, metadataOnly: true}
	watch := func() {
		t.Helper()
		if _, _, err := watchCIPosition(ctx, pool, cievidence.ReceiptsDurable, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, now); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(seqs ...int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into ci_receipt_commits (stream_epoch, seq, verified) select 900, unnest($1::bigint[]), true`, seqs); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (unproved bool, ledgerFrom int64) {
		t.Helper()
		var at *time.Time
		var from *int64
		if err := pool.QueryRow(ctx, `select ack_unproved_at, ledger_from from ci_event_positions where durable = $1 and worker = 0`,
			cievidence.ReceiptsDurable).Scan(&at, &from); err != nil {
			t.Fatal(err)
		}
		if from == nil {
			return at != nil, -1
		}
		return at != nil, *from
	}
	watch()
	if unproved, from := state(); unproved || from != 2 {
		t.Fatalf("the first watch left unproved %t and the ledger starting at %d, want proved from the floor 2", unproved, from)
	}
	commit(3, 4)
	reading.ackFloor = 4
	watch()
	if unproved, _ := state(); unproved {
		t.Fatalf("a floor that passed only committed receipts 3 and 4 is unproved")
	}
	commit(5)
	if _, err := pool.Exec(ctx, `insert into ci_receipt_commits (stream_epoch, seq) values (900, 6)`); err != nil {
		t.Fatal(err)
	}
	reading.ackFloor = 6
	watch()
	if unproved, _ := state(); !unproved {
		t.Errorf("a floor that passed receipt 6 with only a legacy commit marker is proved")
	}
	reading.consumerCreated, reading.ackFloor = 42, 8
	watch()
	if unproved, from := state(); unproved || from != 8 {
		t.Errorf("a re-created durable left unproved %t and the ledger starting at %d, want proved from its floor 8", unproved, from)
	}
	reading.firstSeq, reading.ackFloor = 11, 12
	commit(11, 12)
	watch()
	if unproved, _ := state(); !unproved {
		t.Errorf("a floor that passed receipts 9 and 10, gone from the stream with no commit of either, is proved")
	}
	reading.consumerCreated, reading.ackFloor = 43, 12
	watch()
	if unproved, from := state(); unproved || from != 12 {
		t.Fatalf("the durable created again left unproved %t and the ledger starting at %d, want proved from its floor 12", unproved, from)
	}
	reading.firstSeq, reading.ackFloor = 20, 14
	commit(13, 14)
	watch()
	if unproved, _ := state(); unproved {
		t.Errorf("a floor that passed committed receipts 13 and 14, both gone from the stream, is unproved")
	}
	if _, err := pool.Exec(ctx, `update ci_event_positions set last_applied_seq = 15, fetched_seq = 15
		where durable = $1 and worker = 0`, cievidence.ReceiptsDurable); err != nil {
		t.Fatal(err)
	}
	reading.ackFloor = 16
	watch()
	if unproved, from := state(); unproved || from != 16 {
		t.Errorf("the first watch after an earlier build advanced the position left unproved %t and ledger start %d, want a restart at the observed floor 16", unproved, from)
	}
}

func TestReceiptIntakeUpgradesOnlyAValidLegacyCommitMarker(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	ctx := t.Context()
	makeDedicatedTestStream(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsSubjects)
	stream, err := r.js.StreamInfo(cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := r.js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	valid := laneReceipt("valid-with-legacy-marker", 91, 1)
	if seq := r.publish(valid); seq != 1 {
		t.Fatalf("the valid receipt was stored at %d, want its legacy marker's sequence 1", seq)
	}
	stored, err := r.js.GetMsg(cievidence.ReceiptsStream, 1)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	result, err := cievents.ApplyAlone(ctx, tx, r.registry, cievents.Raw{
		Stream: cievidence.ReceiptsStream, Subject: stored.Subject, Data: stored.Data,
		StreamEpoch: stream.Created.UnixMicro(), StreamSeq: 1, PublishedAt: stored.Time,
	})
	if err != nil || result.Err != nil || len(result.Applied) != 1 {
		t.Fatalf("apply the receipt before its first acknowledgement: %+v, %v", result, err)
	}
	if _, err := tx.Exec(ctx, `insert into ci_receipt_commits (stream_epoch, seq) values ($1, 1), ($1, 2)`,
		stream.Created.UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	intake, _ := r.startLane(cievidence.ReceiptsDurable)
	requireFloor := func(seq uint64, wantUnproved bool) {
		t.Helper()
		r.awaitLane(intake, seq, consumer.Created)
		var unproved, checked bool
		var from int64
		if err := r.pool.QueryRow(ctx, `select ack_unproved_at is not null, ledger_from,
			(ledger_checked_epoch, ledger_checked_consumer_created, ledger_checked_seq) is not distinct from ($2::bigint, $3::bigint, $4::bigint)
			from ci_event_positions where durable = $1 and worker = 0`, cievidence.ReceiptsDurable, stream.Created.UnixMicro(),
			consumer.Created.UnixMicro(), int64(seq)).Scan(&unproved, &from, &checked); err != nil {
			t.Fatal(err)
		}
		if from != 0 || !checked || unproved != wantUnproved {
			t.Fatalf("at floor %d the ledger starts at %d, checked=%t, unproved=%t, want a start at 0, checked=true, unproved=%t", seq, from, checked, unproved, wantUnproved)
		}
	}
	requireFloor(1, false)
	refused := laneReceipt("refused-with-legacy-marker", 92, 2)
	refused.DedupeKey = valid.DedupeKey
	if seq := r.publish(refused); seq != 2 {
		t.Fatalf("the refused receipt was stored at %d, want its legacy marker's sequence 2", seq)
	}
	requireFloor(2, true)
}

func TestAReceiptFloorPastAParkedReceiptIsUnproved(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	makeDedicatedTestStream(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsSubjects)
	consumer, err := r.js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	receipt := laneReceipt("undecodable-receipt", 91, 1)
	seq := r.publishRaw(receipt.Topic, receipt.SourceEventID, []byte("{"))
	intake, _ := r.startLane(cievidence.ReceiptsDurable)
	r.awaitLane(intake, seq, consumer.Created)

	var unproved bool
	var reason string
	if err := r.pool.QueryRow(t.Context(), `select p.ack_unproved_at is not null, parked.reason
		from ci_event_positions p join ci_event_parked parked on parked.stream_epoch = p.stream_epoch and parked.stream_seq = $2
		where p.durable = $1 and p.worker = 0`, cievidence.ReceiptsDurable, int64(seq)).Scan(&unproved, &reason); err != nil {
		t.Fatal(err)
	}
	if reason != cievents.ParkedUndecodable {
		t.Fatalf("receipt %d was parked as %q, want %q", seq, reason, cievents.ParkedUndecodable)
	}
	if !unproved {
		t.Errorf("a floor that acknowledged parked receipt %d is proved", seq)
	}
}

func TestOpenMessagesBecomeQuietAfterLostHandbackIsRecorded(t *testing.T) {
	t.Parallel()
	var open ciOpenMessages
	open.fetched(map[uint64]time.Time{1: time.Now()})
	if open.quiet() {
		t.Fatal("a fetched message is not quiet")
	}
	open.settled(1, settledHandedBack)
	if open.quiet() {
		t.Fatal("a handed-back message is not quiet")
	}
	open.forgetLostHandbacks()
	if !open.quiet() {
		t.Fatal("a recorded, lost handback should not keep the intake busy")
	}
}

// A gap row another writer stored, here the operator's purge of the known extent 3..5 as ci-purge
// writes it (operator_purge, measured), is counted at the intake's next check, once: it adds its 3
// copies, which no earlier counted row named, and no unknown-extent event (design r8 2.4, I2).
// Mutants: one unit per counted row, the base's message count (1 copy; fails); every counted row
// reported of unknown extent (fails).
func TestAGapRowWrittenOutsideTheIntakeCountsAtTheNextCheck(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 1, lastSeq: 5, consumerCreated: 7, now: base, maxAge: time.Hour, quiet: true}
	check := func(at time.Time) []ciGap {
		t.Helper()
		reading.now = at
		_, counted, err := watchCIPosition(t.Context(), pool, ciRigPositionKey, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, at)
		if err != nil {
			t.Fatal(err)
		}
		return counted
	}
	if counted := check(base); len(counted) != 0 {
		t.Fatalf("the first check counted %+v", counted)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured)
		values (1, 3, 5, $1, $2, $2, true, false)`, base, base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	counted := check(base.Add(2 * time.Minute))
	if len(counted) != 1 || counted[0].reason != ciGapRecordedOutside || counted[0].firstSeq != 3 || counted[0].lastSeq != 5 ||
		counted[0].count != 3 || counted[0].unknownExtent {
		t.Fatalf("the check after the purge's row counted %+v, want that row once, 3 copies of known extent", counted)
	}
	if counted := check(base.Add(3 * time.Minute)); len(counted) != 0 {
		t.Fatalf("a later check counted %+v again", counted)
	}
}
