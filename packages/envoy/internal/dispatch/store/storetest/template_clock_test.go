package storetest

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheTemplateClockEndsItsBoundsAtTheGiveUpAndKeepsItsPausesReal holds templateClock to its two
// halves: every bound it arms ends at the give-up it was made with, and its pauses and timers run
// on the wall clock, so a lock-timeout retry still runs.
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
}
