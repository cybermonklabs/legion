package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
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
	hub := hubAtClocks{clocks: []time.Time{at, at.Add(3 * time.Second)}, consumer: bus.CIConsumerState{Exists: true, Created: 7, AckFloorStreamSeq: 10}}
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
		_, fresh, err := watchCIPosition(t.Context(), pool, "dispatch-ci", func(context.Context) (ciStreamReading, error) {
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

// A gap whose extent the intake cannot measure, a consumer or a stream re-created under it, or a
// message left unworked past the stream's maximum age at a guessed sequence, is recorded unmeasured,
// so no covered loss range clears it (ci_lane_gap_to); a measured prefix records a measured row.
// Rows of the two kinds never merge: a measured loss joined to an unmeasured row would never clear,
// and an unmeasured finding joined to a measured row would let that row clear a loss of unknown
// extent.
// Mutants: a re-creation recorded measured (fails); a re-creation merged into an open measured row
// (one row; fails); an oldest-uncommitted marker recorded measured (fails).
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
	store(ciGap{epoch: 3, firstSeq: 9, lastSeq: 9, reason: ciGapOldestUncommitted})
	if rows(1) != "5..7" || rows(3) != "9..9?" {
		t.Fatalf("a measured prefix and an oldest-uncommitted marker recorded %q and %q, want a measured row and an unmeasured one", rows(1), rows(3))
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

// A message left unworked past the copy stream's maximum age is one the alarm guesses at: it records
// the sequence after the intake's fetch, which the lost copies need not be at, so the row stays
// unmeasured. It is located once the intake measures a lost prefix, after the alarm, that starts at
// or before the first copy the durable had not acknowledged at the alarm and reaches past it: every
// copy the alarm feared lost had left the stream by then, so the prefix holds them, and the row
// becomes measured over the prefix's range. A prefix that starts past that copy, as when the
// intake's checkpoint has passed it, locates nothing, and neither does any prefix locate the row of
// a re-created consumer, which the alarm never merges into.
// Mutants: the alarm recorded measured at its guess (13..13 measured; fails); the row located by any
// later prefix (the prefix past the first unacknowledged copy locates it; fails); a re-creation row
// located (fails); the alarm merged into an open re-creation row (one unmeasured row; fails); two
// alarms of one epoch merged, whatever copy each waits on (the prefix of the second locates
// neither; fails).
func TestAnAgeOnlyGapStaysUnmeasuredUntilAPrefixLocatesIt(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := func(finding ciGapFinding) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, _, _, err := storeCIGaps(ctx, tx, finding); err != nil {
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
			' ' order by first_seq, unmeasured, id), '') from ci_event_gaps where stream_epoch = $1`, epoch).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	behind := func(epoch int64, applied uint64) ciPosition {
		return ciPosition{stored: true, epoch: epoch, fetchedSeq: 12, lastAppliedSeq: applied, consumerCreated: 7,
			lastAppliedPublishedAt: base, behindSince: base}
	}
	reading := func(epoch int64, first uint64, at time.Time) ciStreamReading {
		return ciStreamReading{epoch: epoch, firstSeq: first, lastSeq: 20, ackFloor: 9, consumerCreated: 7, metadataOnly: true,
			now: at, maxAge: time.Hour, oldest: base, oldestFound: true}
	}
	alarm := findCIGaps(behind(1, 9), reading(1, 1, base.Add(2*time.Hour)), time.Time{})
	if len(alarm.gaps) != 1 || alarm.gaps[0].reason != ciGapOldestUncommitted {
		t.Fatalf("control: the copy left unworked past the maximum age found %+v, want one oldest-uncommitted gap", alarm.gaps)
	}
	store(alarm)
	if got := rows(1); got != "13..13?" {
		t.Fatalf("the age alarm at the guessed sequence 13 recorded %q, want it unmeasured", got)
	}
	store(findCIGaps(behind(1, 9), reading(1, 15, base.Add(3*time.Hour)), time.Time{}))
	if got := rows(1); got != "10..14 10..14" {
		t.Errorf("a later prefix 10..14 from the first unacknowledged copy 10 left %q, want the alarm's row located and measured over it", got)
	}

	store(findCIGaps(behind(2, 9), reading(2, 1, base.Add(2*time.Hour)), time.Time{}))
	store(findCIGaps(behind(2, 11), reading(2, 15, base.Add(3*time.Hour)), time.Time{}))
	if got := rows(2); got != "12..14 13..13?" {
		t.Errorf("a prefix 12..14 past the first unacknowledged copy 10 left %q, want the alarm's row unmeasured", got)
	}

	store(ciGapFinding{gaps: []ciGap{{epoch: 3, firstSeq: 10, lastSeq: 10, count: 1, from: base, to: base.Add(time.Minute), reason: ciGapConsumerRecreated}}})
	store(findCIGaps(behind(3, 9), reading(3, 1, base.Add(2*time.Hour)), time.Time{}))
	if got := rows(3); got != "10..10? 13..13?" {
		t.Fatalf("an age alarm beside an open re-creation row recorded %q, want two unmeasured rows", got)
	}
	store(findCIGaps(behind(3, 9), reading(3, 15, base.Add(3*time.Hour)), time.Time{}))
	if got := rows(3); got != "10..14 10..14 10..10?" {
		t.Errorf("a prefix 10..14 left %q, want the alarm's row located and the re-creation row unmeasured", got)
	}

	alarmAt := func(floor uint64, at time.Time) {
		t.Helper()
		reading := ciStreamReading{epoch: 4, firstSeq: 1, lastSeq: 30, ackFloor: floor, consumerCreated: 7, metadataOnly: true,
			now: at, maxAge: time.Hour, oldest: base, oldestFound: true}
		store(findCIGaps(ciPosition{stored: true, epoch: 4, fetchedSeq: floor + 3, lastAppliedSeq: floor, consumerCreated: 7,
			lastAppliedPublishedAt: base, behindSince: base}, reading, time.Time{}))
	}
	alarmAt(9, base.Add(2*time.Hour))
	alarmAt(19, base.Add(4*time.Hour))
	if got := rows(4); got != "13..13? 23..23?" {
		t.Fatalf("two age alarms at the unacknowledged copies 10 and 20 recorded %q, want a row of each", got)
	}
	store(ciGapFinding{gaps: []ciGap{{epoch: 4, firstSeq: 20, lastSeq: 24, count: 1, from: base, to: base.Add(5 * time.Hour),
		reason: ciGapRetentionPrefix}}})
	if got := rows(4); got != "13..13? 20..24 20..24" {
		t.Errorf("a prefix 20..24 left %q, want the second alarm's row located and the first still unmeasured", got)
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
	reading := ciStreamReading{epoch: 900, consumerCreated: 41, firstSeq: 1, lastSeq: 20, delivered: 2, ackFloor: 2, now: now}
	watch := func() {
		t.Helper()
		if _, _, err := watchCIPosition(ctx, pool, cievidence.ReceiptsDurable, func(context.Context) (ciStreamReading, error) {
			return reading, nil
		}, now); err != nil {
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
