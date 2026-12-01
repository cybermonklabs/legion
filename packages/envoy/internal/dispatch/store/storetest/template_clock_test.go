package storetest

import (
	"context"
	"errors"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheTemplateClockEndsItsBoundsAtTheGiveUpAndKeepsItsPausesReal holds templateClock to its two
// halves, and templateLockTimeout to the first: every bound it arms, and the lock_timeout, ends at
// the give-up it was made with, and its timers and each pause that ends before that give-up run on
// the wall clock, so a lock-timeout retry still runs there, while a pause past it ends at once.
func TestTheTemplateClockEndsItsBoundsAtTheGiveUpAndKeepsItsPausesReal(t *testing.T) {
	t.Parallel()
	t.Run("bounds use the give-up", func(t *testing.T) {
		t.Parallel()
		// Freeze time between Deadline's span calculation and the clock arming it, so the
		// reported deadline can be compared exactly, regardless of scheduling.
		synctest.Test(t, func(t *testing.T) {
			now := time.Now()
			end := now.Add(time.Hour)
			ctx := context.Background()
			for _, bounded := range []bool{true, false} {
				c := templateClock(end, bounded)
				check := func(name string, arm func(clock.Clock) (context.Context, context.CancelFunc)) {
					t.Helper()
					bound, cancel := arm(c)
					defer cancel()
					if got, ok := bound.Deadline(); ok != bounded || (ok && !got.Equal(end)) {
						t.Errorf("%s deadline = (%v, %t); want bounded=%t at %v", name, got, ok, bounded, end)
					}
					if err := bound.Err(); err != nil {
						t.Errorf("%s ended before the give-up: %v", name, err)
					}
				}
				check("WithTimeout", func(c clock.Clock) (context.Context, context.CancelFunc) {
					return c.WithTimeout(ctx, time.Millisecond)
				})
				check("WithTimeoutCause", func(c clock.Clock) (context.Context, context.CancelFunc) {
					return c.WithTimeoutCause(ctx, time.Millisecond, errors.New("runner timeout"))
				})
				check("WithDeadline", func(c clock.Clock) (context.Context, context.CancelFunc) {
					return c.WithDeadline(ctx, now)
				})
			}
		})
	})
	t.Run("lock timeout uses the give-up", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const span = 7*time.Second + 250*time.Microsecond
			const capTimeout = math.MaxInt32 * time.Millisecond
			now := time.Now()
			if got := templateLockTimeout(now.Add(span), true); got%time.Millisecond != 0 || got < span || got > span+time.Millisecond {
				t.Errorf("bounded lock timeout = %v; want %v rounded up to whole milliseconds", got, span)
			}
			if got := templateLockTimeout(now.Add(-time.Second), true); got != time.Millisecond {
				t.Errorf("past lock timeout = %v; want 1ms", got)
			}
			if got := templateLockTimeout(time.Time{}, false); got != capTimeout {
				t.Errorf("unbounded lock timeout = %v; want %v", got, capTimeout)
			}
			if got := templateLockTimeout(now.AddDate(300, 0, 0), true); got != capTimeout {
				t.Errorf("lock timeout past the cap = %v; want %v", got, capTimeout)
			}
		})
	})
	t.Run("pauses use the wall clock", func(t *testing.T) {
		t.Parallel()
		c := templateClock(testwait.GiveUpAt(t))
		const pause = 20 * time.Millisecond
		started := time.Now()
		if err := c.Sleep(testwait.Context(t), pause); err != nil {
			t.Fatalf("sleep: %v", err)
		}
		if elapsed := time.Since(started); elapsed < pause {
			t.Errorf("sleep returned after %v; want at least %v", elapsed, pause)
		}

		started = time.Now()
		timer := c.NewTimer(pause)
		defer timer.Stop()
		fired := testwait.Receive(t, "the template clock timer to fire", timer.C())
		if elapsed := fired.Sub(started); elapsed < pause {
			t.Errorf("timer fired after %v; want at least %v", elapsed, pause)
		}
	})
	t.Run("lock-timeout retry runs", func(t *testing.T) {
		t.Parallel()
		locking := pgmigrate.Locking{Clock: templateClock(testwait.GiveUpAt(t))}
		attempts := 0
		// The first failure takes the runner's real two-second retry pause once.
		err := locking.RetryLockTimeouts(testwait.Context(t), "m", func(context.Context) error {
			attempts++
			if attempts == 1 {
				return &pgmigrate.LockTimeoutError{Migration: "m", Timeout: pgmigrate.LockTimeout, Err: errors.New("lock timeout")}
			}
			return nil
		})
		if err != nil || attempts != 2 {
			t.Fatalf("retry: %v after %d attempts; want success after two", err, attempts)
		}
	})
	t.Run("a pause past the give-up ends at once", func(t *testing.T) {
		t.Parallel()
		locking := pgmigrate.Locking{Clock: templateClock(time.Now().Add(pgmigrate.LockTimeoutRetryPause/2), true)}
		timedOut := &pgmigrate.LockTimeoutError{Migration: "m", Timeout: pgmigrate.LockTimeout, Err: errors.New("lock timeout")}
		attempts := 0
		started := time.Now()
		err := locking.RetryLockTimeouts(testwait.Context(t), "m", func(context.Context) error {
			attempts++
			return timedOut
		})
		if elapsed := time.Since(started); elapsed >= pgmigrate.LockTimeoutRetryPause {
			t.Errorf("the runner returned after %v; want at once, not after its %v pause", elapsed, pgmigrate.LockTimeoutRetryPause)
		}
		if !errors.Is(err, timedOut) || attempts != 1 {
			t.Fatalf("retry past the give-up: %v after %d attempts; want the lock timeout after one", err, attempts)
		}
	})
}
