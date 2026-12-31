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

type hubAtClocks struct {
	clocks   []time.Time
	reads    int
	consumer envoybustest.CIConsumerState
	oldest   time.Time
}

func (h *hubAtClocks) NotificationStreamInfo(context.Context) (envoybustest.NotificationStreamState, error) {
	now := h.clocks[min(h.reads, len(h.clocks)-1)]
	h.reads++
	return envoybustest.NotificationStreamState{FirstSeq: 1, LastSeq: 10, Epoch: 1, Now: now, MaxAge: time.Hour}, nil
}

func (h *hubAtClocks) CIConsumerInfo(context.Context, string) (envoybustest.CIConsumerState, error) {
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
	pending := envoybustest.CIConsumerState{Exists: true, Created: 7, NumPending: 2, AckFloorStreamSeq: 9}
	for _, row := range []struct {
		name     string
		hub      hubAtClocks
		quiet    bool
		wantGaps int
	}{
		{"t expired; the oldest read finds a later message", hubAtClocks{clocks: []time.Time{at.Add(time.Hour - 2*time.Second), at.Add(time.Hour + time.Second)},
			consumer: pending, oldest: at.Add(10 * time.Second)}, false, 1},
		{"t expired; the durable reads nothing pending", hubAtClocks{clocks: []time.Time{at.Add(time.Hour - 2*time.Second), at.Add(time.Hour + time.Second)},
			consumer: envoybustest.CIConsumerState{Exists: true, Created: 7, AckFloorStreamSeq: 10}}, true, 1},
		{"t still pending at the second read", hubAtClocks{clocks: []time.Time{at.Add(time.Hour - 3*time.Second), at.Add(time.Hour - time.Second)},
			consumer: pending, oldest: at}, false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			reading, _, err := readCIStream(t.Context(), &row.hub, "dispatch-ci", func() bool { return row.quiet })
			if err != nil {
				t.Fatal(err)
			}
			got := findCIGaps(stored, reading, time.Time{})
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
	hub := hubAtClocks{clocks: []time.Time{at, at.Add(3 * time.Second)}, consumer: envoybustest.CIConsumerState{Exists: true, Created: 7, AckFloorStreamSeq: 10}}
	reading, _, err := readCIStream(t.Context(), &hub, "dispatch-ci", func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	got := findCIGaps(stored, reading, time.Time{})
	if len(got.gaps) != 0 || !got.position.behindSince.Equal(at) {
		t.Fatalf("gaps %+v, behind_since %s; want none and the first clock read %s", got.gaps, got.position.behindSince, at)
	}
}

func TestCIGapWatchRecordsConsumerRecreation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedPublishedAt: now.Add(-time.Minute), consumerCreated: 7, behindSince: now.Add(-5 * time.Minute)}
	reading := ciStreamReading{epoch: 1, lastSeq: 20, consumerCreated: 8, now: now, maxAge: time.Hour}
	got := findCIGaps(stored, reading, now)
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
	got := findCIGaps(stored, reading, now)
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
		_, fresh, err := watchCIPosition(t.Context(), pool, "dispatch-ci", func(context.Context, ciPosition) (ciStreamReading, error) {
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
	if got := rows(1); got != "5..9 6..6?" {
		t.Errorf("a measured loss adjacent to both rows recorded %q, want the measured row extended", got)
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
		if _, _, err := watchCIPosition(ctx, pool, envoybustest.DispatchCIDurable, func(context.Context, ciPosition) (ciStreamReading, error) {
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

// The age alarm knows that the copy at the durable's first unacknowledged sequence waited past
// MaxAge, not how far the loss reaches, so its row stays unmeasured and records that sequence as its
// anchor. A measured prefix that holds the anchor proves the loss the alarm saw, and the alarm's row
// resolves into it: once a covered loss range holds the prefix, the lane gap clears. A prefix that
// does not hold the anchor, as after a copy handed back below the applied position, leaves the
// alarm's row as it was.
// Mutants: the alarm's row left unmeasured under a prefix that holds its anchor (the lane gap keeps
// the alarm's end; fails); an alarm row resolved by any prefix of its stream (the row anchored at a
// copy below the applied position clears too; fails).
func TestAMeasuredPrefixHoldingTheAgeAlarmsAnchorResolvesItsRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		applied  uint64
		resolves bool
	}{
		{"a prefix from the anchor", 5, true},
		{"a prefix past a copy handed back below the applied position", 7, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			ctx := t.Context()
			cieventstest.ActivateLongAgo(t, pool)
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			reading := ciStreamReading{epoch: 1, firstSeq: 1, lastSeq: 9, ackFloor: 5, consumerCreated: 7, maxAge: time.Hour, metadataOnly: true}
			check := func(at time.Time, quiet bool) {
				t.Helper()
				reading.now, reading.quiet = at, quiet
				if _, _, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
					return reading, nil
				}, at); err != nil {
					t.Fatal(err)
				}
			}
			laneGapTo := func() *time.Time {
				t.Helper()
				var end *time.Time
				if err := pool.QueryRow(ctx, `select ci_lane_gap_to()`).Scan(&end); err != nil {
					t.Fatal(err)
				}
				return end
			}
			check(base, true)
			if _, err := pool.Exec(ctx, `update ci_event_positions set last_applied_seq = $2 where durable = $1 and worker = 0`,
				envoybustest.DispatchCICopiesPosition, int64(tc.applied)); err != nil {
				t.Fatal(err)
			}
			stall := base.Add(2 * time.Hour)
			check(stall, false)
			alarmEnd := stall.Add(-time.Hour)
			if end := laneGapTo(); end == nil || !end.Equal(alarmEnd) {
				t.Fatalf("control: after the age alarm the lane gap ends at %v, want the alarm's end %s", end, alarmEnd)
			}
			reading.firstSeq = 9
			prefixAt := stall.Add(time.Minute)
			check(prefixAt, false)
			if _, err := pool.Exec(ctx, `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
				receipt_covered_at, receipt_covered_epoch) values (1, $1, 8, 8, $2, $3, 'ready', $3, 2)
				on conflict (stream_epoch, first_seq, last_seq) do update set phase = 'ready', earliest_at = $2, observed_at = $3,
					receipt_covered_at = $3, receipt_covered_epoch = 2`,
				int64(tc.applied)+1, base, prefixAt); err != nil {
				t.Fatal(err)
			}
			var measured int
			if err := pool.QueryRow(ctx, `select count(*) from ci_event_gaps where not unmeasured and first_seq = $1 and last_seq = 8`,
				int64(tc.applied)+1).Scan(&measured); err != nil {
				t.Fatal(err)
			}
			if measured != 1 {
				t.Fatalf("control: the prefix from copy %d to copy 8 recorded %d measured rows, want one", tc.applied+1, measured)
			}
			end := laneGapTo()
			switch {
			case tc.resolves && end != nil:
				t.Errorf("under a covered range holding the measured prefix %d..8, which holds the age alarm's anchor 6, the lane gap ends at %s; want none",
					tc.applied+1, end)
			case !tc.resolves && (end == nil || !end.Equal(alarmEnd)):
				t.Errorf("under a covered range holding the measured prefix %d..8, which does not hold the age alarm's anchor 6, the lane gap ends at %v; want the alarm's end %s",
					tc.applied+1, end, alarmEnd)
			}
		})
	}
}

// Two measured losses with a copy the intake applied between them stay two rows: a loss range of
// each covers only its own, so a merged row no covered range holds whole would keep every status
// before its end marked. A loss adjacent to or inside an open row still extends it, also past the
// 32-bit sequence boundary.
// Mutants: measured losses merged across an applied copy (one row 101..110; fails); the row
// lookup's sequence arithmetic typed as integer (a loss ending at 2147483647 overflows; fails).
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
	store(7, 101, 105)
	store(7, 107, 110)
	if got := rows(7); got != "101..105 107..110" {
		t.Errorf("losses 101..105 and 107..110 with copy 106 applied between them are stored as %q, want two rows", got)
	}
	store(7, 111, 112)
	store(7, 108, 109)
	if got := rows(7); got != "101..105 107..112" {
		t.Errorf("an adjacent loss 111..112 and one inside the open row are stored as %q, want the open row extended to 107..112", got)
	}
	store(8, 2147483640, 2147483647)
	store(8, 2147483648, 3000000000)
	if got := rows(8); got != "2147483640..3000000000" {
		t.Errorf("adjacent losses across the 32-bit sequence boundary are stored as %q, want one row 2147483640..3000000000", got)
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

func TestAGapRowWrittenOutsideTheIntakeCountsAtTheNextCheck(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 1, lastSeq: 5, consumerCreated: 7, now: base, maxAge: time.Hour, quiet: true}
	check := func(at time.Time) []ciGap {
		t.Helper()
		reading.now = at
		_, counted, err := watchCIPosition(t.Context(), pool, "dispatch-ci", func(context.Context, ciPosition) (ciStreamReading, error) {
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
