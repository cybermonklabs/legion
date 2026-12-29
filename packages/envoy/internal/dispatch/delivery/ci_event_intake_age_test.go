package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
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

func (h *hubAtClocks) FirstStoredAfter(context.Context, uint64, []string) (time.Time, bool, bool, error) {
	return h.oldest, !h.oldest.IsZero(), false, nil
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

type hubBelowTheReadFloor struct {
	now      time.Time
	window   time.Duration
	below    bool
	consumer bus.CIConsumerState
}

func (h *hubBelowTheReadFloor) NotificationStreamInfo(context.Context) (bus.NotificationStreamState, error) {
	return bus.NotificationStreamState{FirstSeq: 1, LastSeq: 10, Epoch: 1, Now: h.now, MaxAge: time.Hour}, nil
}

func (h *hubBelowTheReadFloor) CIConsumerInfo(context.Context, string) (bus.CIConsumerState, error) {
	return h.consumer, nil
}

func (h *hubBelowTheReadFloor) FirstStoredAfter(context.Context, uint64, []string) (time.Time, bool, bool, error) {
	return h.now.Add(-h.window), true, h.below, nil
}

// TestAnOwedMessageBelowTheReadFloorStillRecordsItsRetentionGap polls the position watch across
// twice MaxAge with a durable that acknowledges nothing. Below the read floor the oldest pending
// answer is bounded by the floor's store time, one window behind the clock and refreshed at every
// poll; the stored behind_since must not move with it, or the owed message ages out of the stream
// and no gap is ever recorded. Above the floor the answer is a message's own store time, which
// behind_since follows. The dedicated copy stream reads its own retained head's store time
// (readDedicatedCIStream), a measured time with its own retention-prefix check, so it stays
// unbounded.
func TestAnOwedMessageBelowTheReadFloorStillRecordsItsRetentionGap(t *testing.T) {
	t.Parallel()
	const window, poll, maxAge = 20 * time.Minute, 5 * time.Minute, time.Hour
	for _, row := range []struct {
		name     string
		below    bool
		wantGaps int
	}{
		{"the owed message lies below the read floor", true, 1},
		{"the owed message is read above the floor", false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			hub := &hubBelowTheReadFloor{window: window, below: row.below, consumer: bus.CIConsumerState{
				Exists: true, Created: 7, NumPending: 2, AckFloorStreamSeq: 9, DeliveredStreamSeq: 9}}
			behindSince := func() time.Time {
				t.Helper()
				var at time.Time
				if err := pool.QueryRow(t.Context(), `select behind_since from ci_event_positions
					where durable = $1 and worker = 0`, bus.DispatchCIDurable).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at.UTC()
			}
			var recorded []ciGap
			var afterTheFirstPoll time.Time
			for at := base; !at.After(base.Add(2 * maxAge)); at = at.Add(poll) {
				hub.now = at
				_, counted, err := watchCIPosition(t.Context(), pool, bus.DispatchCIDurable,
					func(ctx context.Context) (ciStreamReading, error) {
						reading, _, err := readCIStream(ctx, hub, bus.DispatchCIDurable, func() bool { return false })
						return reading, err
					}, at)
				if err != nil {
					t.Fatal(err)
				}
				recorded = append(recorded, counted...)
				if at.Equal(base) {
					afterTheFirstPoll = behindSince()
				}
			}
			if len(recorded) != row.wantGaps {
				t.Fatalf("the polls from %s to %s recorded gaps %+v, want %d", base, hub.now, recorded, row.wantGaps)
			}
			if row.wantGaps != 0 && (recorded[0].reason != ciGapOldestUncommitted || !recorded[0].from.Equal(base)) {
				t.Fatalf("gap %+v, want one %s from the last measured oldest time %s", recorded[0], ciGapOldestUncommitted, base)
			}
			kept := behindSince()
			if row.below && !kept.Equal(afterTheFirstPoll) {
				t.Fatalf("the stored behind_since moved from %s to %s under answers bounded by the floor, want it kept",
					afterTheFirstPoll, kept)
			}
			if !row.below && !kept.Equal(hub.now.Add(-window)) {
				t.Fatalf("the stored behind_since is %s, want the measured store time %s", kept, hub.now.Add(-window))
			}
		})
	}
}
