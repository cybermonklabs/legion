package delivery

import (
	"context"
	"github.com/google/uuid"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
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
	got := findCIGaps(stored, reading, ciDeliveryFrontier{}, now)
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
	got := findCIGaps(stored, reading, ciDeliveryFrontier{}, now)
	if len(got.gaps) != 0 || !got.position.behindSince.Equal(stored.behindSince) {
		t.Fatalf("finding = %+v, want no gap and the stored oldest time", got)
	}
	reading.quiet = true
	got = findCIGaps(stored, reading, ciDeliveryFrontier{}, now)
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
	if got := findCIGaps(young, reading, ciDeliveryFrontier{}, now); len(got.gaps) != 0 {
		t.Fatalf("a message 2 s short of MaxAge records gaps %+v, want none", got.gaps)
	}
	old := young
	old.behindSince = now.Add(-time.Hour - time.Second)
	got := findCIGaps(old, reading, ciDeliveryFrontier{}, now)
	if len(got.gaps) != 1 || got.gaps[0].from.After(got.gaps[0].to) {
		t.Fatalf("a message 1 s past MaxAge records gaps %+v, want one whose from is not after its to", got.gaps)
	}
}

type hubAtClocks struct {
	clocks   []time.Time
	reads    int
	consumer bus.CIConsumerState
	oldest   time.Time
}

func (h *hubAtClocks) NotificationStreamInfo(context.Context) (bus.NotificationStreamState, error) {
	now := h.clocks[min(h.reads, len(h.clocks)-1)]
	h.reads++
	return bus.NotificationStreamState{FirstSeq: 1, LastSeq: 10, Epoch: 1, Now: now, MaxAge: time.Hour}, nil
}

func (h *hubAtClocks) CIConsumerInfo(context.Context, string) (bus.CIConsumerState, error) {
	return h.consumer, nil
}

func (h *hubAtClocks) FirstStoredAfter(context.Context, uint64, []string) (time.Time, bool, error) {
	return h.oldest, !h.oldest.IsZero(), nil
}

func TestAMessageThatExpiresBetweenTheClockAndTheOldestReadRecordsAGap(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedSeq: 9, consumerCreated: 7,
		lastAppliedPublishedAt: at.Add(-time.Minute), behindSince: at}
	pending := bus.CIConsumerState{Exists: true, Created: 7, NumPending: 2, AckFloorStreamSeq: 9}
	for _, row := range []struct {
		name     string
		hub      hubAtClocks
		quiet    bool
		wantGaps int
	}{
		{"t expired; the oldest read finds a later message", hubAtClocks{clocks: []time.Time{at.Add(time.Hour - 2*time.Second), at.Add(time.Hour + time.Second)},
			consumer: pending, oldest: at.Add(10 * time.Second)}, false, 1},
		{"t expired; the durable reads nothing pending", hubAtClocks{clocks: []time.Time{at.Add(time.Hour - 2*time.Second), at.Add(time.Hour + time.Second)},
			consumer: bus.CIConsumerState{Exists: true, Created: 7, AckFloorStreamSeq: 10}}, true, 1},
		{"t still pending at the second read", hubAtClocks{clocks: []time.Time{at.Add(time.Hour - 3*time.Second), at.Add(time.Hour - time.Second)},
			consumer: pending, oldest: at}, false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			reading, _, err := readCIStream(t.Context(), &row.hub, "dispatch-ci", func() bool { return row.quiet })
			if err != nil {
				t.Fatal(err)
			}
			got := findCIGaps(stored, reading, ciDeliveryFrontier{}, time.Time{})
			if len(got.gaps) != row.wantGaps {
				t.Fatalf("gaps %+v (the time rule judged t at %s); want %d", got.gaps, reading.now, row.wantGaps)
			}
			if row.wantGaps == 1 && (!got.gaps[0].from.Equal(at) || got.gaps[0].from.After(got.gaps[0].to)) {
				t.Errorf("gap %+v; want one from t, its from not after its to", got.gaps[0])
			}
			if row.wantGaps == 0 && !got.position.behindSince.Equal(at) {
				t.Errorf("behind_since moved to %s; want it kept at t, still pending", got.position.behindSince)
			}
		})
	}
}

func TestAQuietCheckStampsBehindSinceWithTheClockReadBeforeTheDurable(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedSeq: 10, consumerCreated: 7,
		lastAppliedPublishedAt: at.Add(-time.Minute), behindSince: at.Add(-time.Minute)}
	hub := hubAtClocks{clocks: []time.Time{at, at.Add(3 * time.Second)}, consumer: bus.CIConsumerState{Exists: true, Created: 7, AckFloorStreamSeq: 10}}
	reading, _, err := readCIStream(t.Context(), &hub, "dispatch-ci", func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	got := findCIGaps(stored, reading, ciDeliveryFrontier{}, time.Time{})
	if len(got.gaps) != 0 || !got.position.behindSince.Equal(at) {
		t.Fatalf("gaps %+v, behind_since %s; want none and the first clock read %s", got.gaps, got.position.behindSince, at)
	}
}

func TestCIGapWatchRecordsConsumerRecreation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedPublishedAt: now.Add(-time.Minute), consumerCreated: 7, behindSince: now.Add(-5 * time.Minute)}
	reading := ciStreamReading{epoch: 1, lastSeq: 20, consumerCreated: 8, now: now, maxAge: time.Hour}
	got := findCIGaps(stored, reading, ciDeliveryFrontier{}, now)
	if len(got.gaps) != 1 || got.gaps[0].firstSeq != 11 || got.gaps[0].count != 1 || got.position.consumerCreated != 8 {
		t.Fatalf("finding = %+v, want one unknown-size gap from sequence 11 and the new consumer creation time", got)
	}
	if !got.gaps[0].from.Equal(stored.behindSince) {
		t.Fatalf("gap from %s, want the oldest uncommitted message's time %s", got.gaps[0].from, stored.behindSince)
	}
}

func TestOtherSubjectsOfTheSharedStreamNeverReadAsAGapUnit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedSeq: 10,
		consumerCreated: 7, behindSince: now.Add(-time.Minute)}
	reading := ciStreamReading{epoch: 1, firstSeq: 100, lastSeq: 101, consumerCreated: 7,
		now: now, maxAge: time.Hour, oldestFound: true, oldest: now.Add(-time.Second)}
	got := findCIGaps(stored, reading, ciDeliveryFrontier{}, now)
	if len(got.gaps) != 0 || got.position.fetchedSeq != stored.fetchedSeq {
		t.Fatalf("finding = %+v, want no gap and unchanged fetch position", got)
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
		_, fresh, err := watchCIPosition(t.Context(), pool, "dispatch-ci", func(context.Context) (ciStreamReading, error) {
			return reading, nil
		}, ciDeliveryFrontier{}, uuid.Nil, nil, at)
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
// row. Rows of the two kinds never merge: a measured loss joined to an unmeasured row would never
// clear, and an unmeasured finding joined to a measured row would let that row clear a loss of
// unknown extent.
// Mutants: a re-creation or an age alarm recorded measured (fails); a re-creation or an age alarm
// merged into an open measured row (one row; fails).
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
		t.Errorf("a proved loss adjacent to both rows recorded %q, want a row of its own", got)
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
		if _, _, err := watchCIPosition(ctx, pool, bus.DispatchCIDurable, func(context.Context) (ciStreamReading, error) {
			return reading, nil
		}, ciDeliveryFrontier{}, uuid.Nil, nil, at); err != nil {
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

// The age alarm of #13897 knew that the copy at the durable's first unacknowledged sequence waited
// past MaxAge, not how far the loss reached, so its row is unmeasured and records that sequence as
// its anchor (unapplied_from). The copy lane writes no age alarm, but a database that ran #13897 can
// hold such a row. A proof that holds the anchor proves the loss the alarm saw, and the alarm's row
// resolves into it at the anchor, also where an operator's row already names and counted the
// proof's copies: once a covered loss range holds the proof, the lane gap clears. A proof that does
// not hold the anchor, as after a copy handed back below the delivered one, leaves the alarm's row
// as it was.
// Mutants: the alarm's row left unmeasured under a proof that holds its anchor (the lane gap keeps
// the alarm's end; fails); an alarm row resolved by any proof of its stream (the row anchored before
// the proof 8..8 clears too; fails).
func TestAMeasuredPrefixHoldingTheAgeAlarmsAnchorResolvesItsRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// delivered is the copy the proof follows: the next delivery, copy 9, proves
		// delivered+1..8 lost. purged writes an operator's row of that range before the proof.
		delivered        uint64
		purged, resolves bool
	}{
		{"a proof from the anchor", 5, false, true},
		{"a proof from the anchor whose copies an operator's row counted", 5, true, true},
		{"a proof past the anchor", 7, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			ctx := t.Context()
			cieventstest.ActivateLongAgo(t, pool)
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			alarmEnd := base.Add(time.Hour)
			if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, counted_at, unmeasured, unapplied_from)
				values (1, 6, 6, $1, $2, $2, true, 6)`, base, alarmEnd); err != nil {
				t.Fatal(err)
			}
			reading := ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: true,
				quiet: true, firstSeq: 1, lastSeq: tc.delivered, ackFloor: tc.delivered}
			frontier := ciDeliveryFrontier{}
			watch := func(at time.Time) {
				t.Helper()
				reading.now = at
				finding, _, err := watchCIPosition(ctx, pool, bus.DispatchCICopiesPosition, func(context.Context) (ciStreamReading, error) {
					return reading, nil
				}, frontier, uuid.Nil, nil, at)
				if err != nil {
					t.Fatal(err)
				}
				frontier = finding.frontier
			}
			laneGapTo := func() *time.Time {
				t.Helper()
				var end *time.Time
				if err := pool.QueryRow(ctx, `select ci_lane_gap_to()`).Scan(&end); err != nil {
					t.Fatal(err)
				}
				return end
			}
			watch(alarmEnd.Add(time.Minute))
			if end := laneGapTo(); end == nil || !end.Equal(alarmEnd) {
				t.Fatalf("control: with the age alarm's row anchored at 6 the lane gap ends at %v, want the alarm's end %s", end, alarmEnd)
			}
			if tc.purged {
				if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured)
					values (1, $1, 8, $2, $3, $3, true, false)`, int64(tc.delivered)+1, base, alarmEnd.Add(2*time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			reading.quiet = false
			delivered := alarmEnd.Add(3 * time.Minute)
			reading.deliveries = []ciDelivery{{seq: tc.delivered, consumerSeq: 1, published: delivered}}
			watch(delivered)
			proof := alarmEnd.Add(4 * time.Minute)
			reading.lastSeq, reading.deliveries = 9, []ciDelivery{{seq: 9, consumerSeq: 2, published: proof}}
			watch(proof)
			tag, err := pool.Exec(ctx, `update ci_loss_recovery set phase = 'ready', receipt_covered_at = $2, receipt_covered_epoch = 2
				where stream_epoch = 1 and first_seq = $1 and last_seq = 8 and durable_proved`, int64(tc.delivered)+1, proof.Add(time.Minute))
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("control: cover the proved loss range %d..8: %d rows, %v; want the proof's one range", tc.delivered+1, tag.RowsAffected(), err)
			}
			var first, last int64
			var unmeasured bool
			if err := pool.QueryRow(ctx, `select first_seq, last_seq, unmeasured from ci_event_gaps where unapplied_from = 6`).Scan(&first, &last, &unmeasured); err != nil {
				t.Fatal(err)
			}
			end := laneGapTo()
			switch {
			case tc.resolves && (end != nil || unmeasured || first != 6 || last != 6):
				t.Errorf("under a covered range holding the proof %d..8, which holds the age alarm's anchor 6, the alarm's row is %d..%d, unmeasured %t, and the lane gap ends at %v; want the row measured at 6..6 and no lane gap",
					tc.delivered+1, first, last, unmeasured, end)
			case !tc.resolves && (end == nil || !end.Equal(alarmEnd) || !unmeasured):
				t.Errorf("under a covered range holding the proof %d..8, which does not hold the age alarm's anchor 6, the alarm's row is unmeasured %t and the lane gap ends at %v; want the row unmeasured and the alarm's end %s",
					tc.delivered+1, unmeasured, end, alarmEnd)
			}
		})
	}
}

// A loss range the durable proved is a gap row of its own extent, never merged with another, so
// the loss range that covers it holds it whole (ci_lane_gap_to): a loss beside an open row or past
// the 32-bit sequence boundary is a row of its own, and a range proved again, or inside a row that
// names its copies, adds none, since the rows of an epoch never name a copy twice.
// Mutants: proved losses merged when adjacent (one row 107..112; fails); a proved range inside a
// row written whole (a row 108..109; fails); the row lookup's sequence arithmetic typed as integer
// (a loss ending at 2147483647 overflows; fails).
func TestProvedLossesStayRowsOfTheirOwnExtent(t *testing.T) {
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
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(first_seq || '..' || last_seq, ' ' order by first_seq, last_seq), '')
			from ci_event_gaps where stream_epoch = $1`, epoch).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	store(7, 101, 105)
	store(7, 107, 110)
	store(7, 111, 112)
	store(7, 108, 109)
	store(7, 107, 110)
	if got := rows(7); got != "101..105 107..110 111..112" {
		t.Errorf("proved losses 101..105, 107..110, 111..112, 108..109 and 107..110 again are stored as %q, want one row of each range but 108..109, which 107..110 holds", got)
	}
	store(8, 2147483640, 2147483647)
	store(8, 2147483648, 3000000000)
	if got := rows(8); got != "2147483640..2147483647 2147483648..3000000000" {
		t.Errorf("proved losses across the 32-bit sequence boundary are stored as %q, want a row of each", got)
	}
}

// The intake's position for the receipt durable follows the broker's acknowledgement floor, and the
// floor moves past a receipt the intake never committed when a delivery limit drops it or a durable
// is re-created at the tail. So the intake keeps a ledger of the receipts it commits
// (ci_receipt_commits) and the floor at which that ledger starts (ledger_from): it starts when the
// position is first written, when the durable is created again, and on the first watch of a position
// a build before this one wrote, with no check of the receipts below it. Each later floor that passes
// a retained receipt with no commit marks the position unproved (ack_unproved_at) until the durable
// is created again; a floor that passes only committed receipts, or receipts gone from the stream,
// proves nothing wrong.
// Mutants: the floor trusted without the commits (the dropped receipt 6 leaves the floor proved;
// fails); expired receipts counted as dropped (fails); a re-created durable keeping the mark or the
// old ledger start (fails); a position from an earlier build checked against an empty ledger (it is
// marked unproved; fails).
func TestAReceiptFloorPastAnUncommittedReceiptIsUnproved(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 900, consumerCreated: 41, firstSeq: 1, lastSeq: 20, delivered: 2, ackFloor: 2, now: now}
	watch := func() {
		t.Helper()
		if _, _, err := watchCIPosition(ctx, pool, cievidence.ReceiptsDurable, func(context.Context) (ciStreamReading, error) {
			return reading, nil
		}, ciDeliveryFrontier{}, uuid.Nil, nil, now); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(seqs ...int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into ci_receipt_commits (stream_epoch, seq) select 900, unnest($1::bigint[])`, seqs); err != nil {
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
	reading.ackFloor = 6
	watch()
	if unproved, _ := state(); !unproved {
		t.Errorf("a floor that passed receipt 6, which the intake never committed, is proved")
	}
	reading.consumerCreated, reading.ackFloor = 42, 8
	watch()
	if unproved, from := state(); unproved || from != 8 {
		t.Errorf("a re-created durable left unproved %t and the ledger starting at %d, want proved from its floor 8", unproved, from)
	}
	reading.firstSeq, reading.ackFloor = 11, 12
	commit(11, 12)
	watch()
	if unproved, _ := state(); unproved {
		t.Errorf("a floor that passed committed receipts 11 and 12 and receipts 9 and 10 gone from the stream is unproved")
	}
	if _, err := pool.Exec(ctx, `update ci_event_positions set ledger_from = null where durable = $1`, cievidence.ReceiptsDurable); err != nil {
		t.Fatal(err)
	}
	reading.ackFloor = 15
	watch()
	if unproved, from := state(); unproved || from != 15 {
		t.Errorf("the first watch of a position an earlier build wrote left unproved %t and the ledger starting at %d, want proved from the floor 15", unproved, from)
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

func TestAGapRowWrittenOutsideTheIntakeCountsAtTheNextCheck(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 1, lastSeq: 5, consumerCreated: 7, now: base, maxAge: time.Hour, quiet: true}
	check := func(at time.Time) []ciGap {
		t.Helper()
		reading.now = at
		_, counted, err := watchCIPosition(t.Context(), pool, "dispatch-ci", func(context.Context) (ciStreamReading, error) {
			return reading, nil
		}, ciDeliveryFrontier{}, uuid.Nil, nil, at)
		if err != nil {
			t.Fatal(err)
		}
		return counted
	}
	if counted := check(base); len(counted) != 0 {
		t.Fatalf("the first check counted %+v", counted)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values (1, 3, 5, $1, $2, $2)`, base, base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	counted := check(base.Add(2 * time.Minute))
	if len(counted) != 1 || counted[0].reason != ciGapRecordedOutside || counted[0].firstSeq != 3 || counted[0].lastSeq != 5 || counted[0].count != 1 {
		t.Fatalf("the check after the purge's row counted %+v, want that row once", counted)
	}
	if counted := check(base.Add(3 * time.Minute)); len(counted) != 0 {
		t.Fatalf("a later check counted %+v again", counted)
	}
}

// TestAnUnprovedTailItsCoveredRangeHoldsLeavesNoLaneGap pins the extent of an unproved tail. The
// lane names the tail's copies exactly, so its gap row is measured, and once a covered loss range
// holds it, the lane gap that marks statuses status_before_lane_gap no longer reaches it: the
// receipts of its copies carry what is missing.
// Mutant: unproved rows stored as of unknown extent (the lane gap holds; fails).
func TestAnUnprovedTailItsCoveredRangeHoldsLeavesNoLaneGap(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	cieventstest.ActivateLongAgo(t, pool)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	watch := func(reading ciStreamReading) {
		t.Helper()
		if _, _, err := watchCIPosition(ctx, pool, bus.DispatchCICopiesPosition, func(context.Context) (ciStreamReading, error) {
			return reading, nil
		}, ciDeliveryFrontier{}, uuid.Nil, nil, reading.now); err != nil {
			t.Fatal(err)
		}
	}
	quiet := ciStreamReading{epoch: 1, firstSeq: 1, lastSeq: 3, ackFloor: 3, delivered: 3, consumerCreated: 7, metadataOnly: true,
		proveLoss: true, filterCovers: true, startsAtFirst: true, quiet: true, now: base}
	watch(quiet)
	quiet.firstSeq, quiet.lastSeq, quiet.now = 6, 5, base.Add(time.Minute)
	watch(quiet)
	var first, last int64
	var unmeasured bool
	if err := pool.QueryRow(ctx, `select first_seq, last_seq, unmeasured from ci_event_gaps`).Scan(&first, &last, &unmeasured); err != nil {
		t.Fatal(err)
	}
	if first != 4 || last != 5 {
		t.Fatalf("the quiet tail recorded the gap row %d..%d, want 4..5", first, last)
	}
	tag, err := pool.Exec(ctx, `update ci_loss_recovery set phase = 'ready', receipt_covered_at = $1, receipt_covered_epoch = 2
		where stream_epoch = 1 and first_seq = 4 and last_seq = 5 and not durable_proved`, base.Add(2*time.Minute))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("cover the tail's loss range: %d rows, %v", tag.RowsAffected(), err)
	}
	var end *time.Time
	if err := pool.QueryRow(ctx, `select ci_lane_gap_to()`).Scan(&end); err != nil {
		t.Fatal(err)
	}
	if unmeasured || end != nil {
		t.Fatalf("the tail's gap row 4..5 is unmeasured=%t, and under its covered loss range the lane gap ends at %v, want measured and no lane gap", unmeasured, end)
	}
}
