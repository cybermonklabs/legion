package store

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// MovedPostsCopyHoldForTest is how long a batch of the copy of the moved posts is to hold its rows.
const MovedPostsCopyHoldForTest = movedPostsCopyHold

// MovedPostsCopyFirstBatchForTest is how many messages the copy's first batch reads.
func MovedPostsCopyFirstBatchForTest() int { return movedPostsCopySteps[0].batch }

// TestTheCopyBatchSizeFollowsItsHold holds the batch sizing of the copy of the moved posts
// (nextMovedPostsCopyBatch) to its rule, for a step measured at 5,000 rows, its ceiling: the floor
// is a sixteenth of the measured size and at least one row; a batch that held past the target
// halves the next, never below the floor; one that held under half the target grows the next
// toward the ceiling, at most doubling; one in between keeps its size. A run of slow batches walks
// down to the floor and stays there, and a run of fast ones back up to the ceiling. Production
// change that fails it: no floor clamp, so slow batches go below the floor.
func TestTheCopyBatchSizeFollowsItsHold(t *testing.T) {
	t.Parallel()
	const target = 500 * time.Millisecond
	const ceiling = 5000
	floor := movedPostsCopyFloor(ceiling)
	if floor != 312 {
		t.Errorf("the floor of a step measured at %d rows is %d, want a sixteenth of it, 312", ceiling, floor)
	}
	if small := movedPostsCopyFloor(10); small != 1 {
		t.Errorf("the floor of a step measured at 10 rows is %d, want at least one row", small)
	}
	for _, row := range []struct {
		what string
		rows int
		held time.Duration
		want int
	}{
		{"a batch over the target halves", 4000, 600 * time.Millisecond, 2000},
		{"a slow batch near the floor halves only to it", 400, 2 * time.Second, floor},
		{"a slow batch at the floor stays at it", floor, 2 * time.Second, floor},
		{"a single post below the floor stays single after a slow hold", 1, 2 * time.Second, 1},
		{"a small batch below the floor does not grow after a slow hold", 8, 2 * time.Second, 8},
		{"a batch under half the target doubles", 1000, 100 * time.Millisecond, 2000},
		{"a fast batch near the ceiling grows only to it", 3000, 100 * time.Millisecond, ceiling},
		{"a fast batch at the ceiling stays at it", ceiling, 10 * time.Millisecond, ceiling},
		{"a batch between half the target and the target keeps its size", 1000, 300 * time.Millisecond, 1000},
		{"a batch at the target keeps its size", 1000, target, 1000},
		{"a batch at half the target keeps its size", 1000, target / 2, 1000},
	} {
		if got := nextMovedPostsCopyBatch(row.rows, row.held, target, floor, ceiling); got != row.want {
			t.Errorf("%s: after %d rows held %s the next batch is %d rows, want %d", row.what, row.rows, row.held, got, row.want)
		}
	}
	rows := ceiling
	for range 10 {
		if rows = nextMovedPostsCopyBatch(rows, 2*time.Second, target, floor, ceiling); rows < floor {
			t.Fatalf("a run of slow batches went to %d rows, below the floor %d", rows, floor)
		}
	}
	if rows != floor {
		t.Errorf("ten slow batches from the ceiling left the size at %d, want the floor %d", rows, floor)
	}
	for range 10 {
		rows = nextMovedPostsCopyBatch(rows, time.Millisecond, target, floor, ceiling)
	}
	if rows != ceiling {
		t.Errorf("ten fast batches from the floor left the size at %d, want the ceiling %d", rows, ceiling)
	}
}

// TestABatchOfMovedPostsWaitsAMinuteForAHeldLock: production's writers hold locks for many seconds
// while the copy runs, so a batch whose lock another writer holds for 59 seconds still commits, and
// one whose lock is held for good fails within two seconds after the minute, with the lock's own
// error. Production change that fails it: a patience of ten seconds.
func TestABatchOfMovedPostsWaitsAMinuteForAHeldLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		held    time.Duration
		commits bool
	}{
		{"held for 59 seconds", 59 * time.Second, true},
		{"held for good", time.Hour, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				_, err := retryMovedPostsBatch(t.Context(), "the test", movedPostsPatience, func() error {
					if time.Since(began) < row.held {
						return ErrLockBound
					}
					return nil
				})
				stood := time.Since(began)
				if row.commits {
					if err != nil {
						t.Fatalf("a batch whose lock was held for %s failed after %s: %v", row.held, stood, err)
					}
					return
				}
				if !errors.Is(err, ErrLockBound) || stood < time.Minute || stood > time.Minute+2*time.Second {
					t.Fatalf("a batch whose lock was held for good ended after %s with %v, want the lock's error a minute after its start", stood, err)
				}
			})
		})
	}
}
