package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCIGapWatchUsesStoredOldestBeforeAdvancing(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedSeq: 10,
		lastAppliedPublishedAt: now.Add(-time.Hour), consumerCreated: 7, behindSince: now.Add(-2 * time.Hour)}
	reading := ciStreamReading{epoch: 1, lastSeq: 10, consumerCreated: 7, now: now,
		maxAge: time.Hour, fetchWait: time.Second, oldest: now.Add(-time.Minute), oldestFound: true}
	got := findCIGaps(stored, reading, now)
	if len(got.gaps) != 1 || !got.gaps[0].from.Equal(stored.behindSince) || !got.gaps[0].to.Equal(now.Add(-time.Hour)) {
		t.Fatalf("gaps = %+v, want one from stored oldest to the expiry boundary", got.gaps)
	}
	if !got.position.behindSince.Equal(reading.oldest) {
		t.Fatalf("behind_since = %s, want oldest pending %s", got.position.behindSince, reading.oldest)
	}
}

func TestCIGapWatchKeepsOldestWhenPendingMessagesAreMissing(t *testing.T) {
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

func TestCIGapWatchRecordsConsumerRecreation(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedPublishedAt: now.Add(-time.Minute), consumerCreated: 7, behindSince: now}
	reading := ciStreamReading{epoch: 1, lastSeq: 20, consumerCreated: 8, now: now, maxAge: time.Hour}
	got := findCIGaps(stored, reading, now)
	if len(got.gaps) != 1 || got.gaps[0].firstSeq != 11 || got.gaps[0].count != 1 || got.position.consumerCreated != 8 {
		t.Fatalf("finding = %+v, want one unknown-size gap from sequence 11 and the new consumer creation time", got)
	}
}

func TestOtherSubjectsOfTheSharedStreamNeverReadAsAGapUnit(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 1, fetchedSeq: 10, lastAppliedSeq: 10,
		consumerCreated: 7, behindSince: now.Add(-time.Minute)}
	// The stream's first sequence can move past unrelated, acknowledged subjects.
	reading := ciStreamReading{epoch: 1, firstSeq: 100, lastSeq: 101, consumerCreated: 7,
		now: now, maxAge: time.Hour, oldestFound: true, oldest: now.Add(-time.Second)}
	got := findCIGaps(stored, reading, now)
	if len(got.gaps) != 0 || got.position.fetchedSeq != stored.fetchedSeq {
		t.Fatalf("finding = %+v, want no gap and unchanged fetch position", got)
	}
}

func TestCIGapEpisodesCloseOnlyAtQuietChecks(t *testing.T) {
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
