package store

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestALockBoundBatchWaitsAMinuteForAHeldLock: production's writers hold locks for many seconds, so
// a batch whose lock another writer holds for 59 seconds still commits, and one whose lock is held
// for good fails within two seconds after the minute, with the lock's own error. Production change
// that fails it: a patience of ten seconds.
func TestALockBoundBatchWaitsAMinuteForAHeldLock(t *testing.T) {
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
				err := retryLockBoundBatch(t.Context(), "the test", func() error {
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

func TestALockBoundBatchRunsAgainAfterALockErrorAlone(t *testing.T) {
	t.Parallel()
	for code, runs := range map[string]int{pgerrcode.DeadlockDetected: 2, pgerrcode.LockNotAvailable: 2, pgerrcode.CheckViolation: 1} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ran := 0
				err := retryLockBoundBatch(t.Context(), "the test", func() error {
					if ran++; ran == 1 {
						return &pgconn.PgError{Code: code}
					}
					return nil
				})
				if ran != runs || (err == nil) != (runs == 2) {
					t.Errorf("the batch ran %d times and ended with %v, want %d runs", ran, err, runs)
				}
			})
		})
	}
}
