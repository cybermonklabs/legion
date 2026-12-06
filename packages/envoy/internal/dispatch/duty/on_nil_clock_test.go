package duty_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// callWithNilClock runs f, a call of an On form with a nil clock, and fails the test by the
// form's name when the call panics, rather than crashing the test binary.
func callWithNilClock(t *testing.T, form string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s with a nil clock panicked: %v", form, r)
		}
	}()
	f()
}

// LeaseCallOn given a nil clock arms its bound on the wall clock: inside a synctest bubble the
// deadline is the bubble's now plus LeaseCallTimeout exactly.
func TestLeaseCallOnANilClockBoundsOnTheWallClock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		want := time.Now().Add(duty.LeaseCallTimeout)
		callWithNilClock(t, "LeaseCallOn", func() {
			ctx, cancel := duty.LeaseCallOn(nil)
			defer cancel()
			if got, ok := ctx.Deadline(); !ok || !got.Equal(want) {
				t.Fatalf("LeaseCallOn deadline = %v (set: %t), want %v", got, ok, want)
			}
		})
	})
}

// refusedLeases records when a tick tries to take a lease without opening a connection.
type refusedLeases struct {
	mu       sync.Mutex
	attempts []time.Time
}

func (l *refusedLeases) Acquire(context.Context) (*pgxpool.Conn, error) {
	l.mu.Lock()
	l.attempts = append(l.attempts, time.Now())
	l.mu.Unlock()
	return nil, errors.New("test refuses the lease connection")
}

func (l *refusedLeases) taken() []time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.attempts)
}

func requireNilClockTicks(t *testing.T, form string, run func(context.Context, *slog.Logger, duty.Leases, string, time.Duration, func(context.Context))) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		const interval = time.Minute
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		leases := &refusedLeases{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		start := time.Now()
		go func() {
			defer close(done)
			callWithNilClock(t, form, func() {
				run(ctx, logger, leases, form, interval, func(context.Context) {
					t.Errorf("%s ran a pass without a lease", form)
				})
			})
		}()
		requireAttempts := func(want ...time.Time) {
			t.Helper()
			got := leases.taken()
			if !slices.EqualFunc(got, want, time.Time.Equal) {
				t.Fatalf("%s tried to acquire a lease at %v, want %v", form, got, want)
			}
		}
		synctest.Wait()
		if t.Failed() {
			return
		}
		requireAttempts(start)
		time.Sleep(interval)
		synctest.Wait()
		requireAttempts(start, start.Add(interval))
		stop(t, form, cancel, done)
	})
}

// RunLeasedOn given a nil clock ticks on the wall clock: its first tick comes at start and the
// next one interval later on the bubble's clock.
func TestRunLeasedOnANilClockTicksOnTheWallClock(t *testing.T) {
	t.Parallel()
	requireNilClockTicks(t, "RunLeasedOn", func(ctx context.Context, logger *slog.Logger, leases duty.Leases, name string, interval time.Duration, pass func(context.Context)) {
		duty.RunLeasedOn(ctx, nil, logger, leases, name, interval, duty.TickAtStart, pass)
	})
}

// RunLeasedAfterEachPassOn given a nil clock waits on the wall clock: its first tick comes at
// start and, the lease refused, the next one interval later on the bubble's clock.
func TestRunLeasedAfterEachPassOnANilClockTicksOnTheWallClock(t *testing.T) {
	t.Parallel()
	requireNilClockTicks(t, "RunLeasedAfterEachPassOn", func(ctx context.Context, logger *slog.Logger, leases duty.Leases, name string, interval time.Duration, pass func(context.Context)) {
		duty.RunLeasedAfterEachPassOn(ctx, nil, logger, leases, name, interval, func(ctx context.Context, _ time.Duration) time.Duration {
			pass(ctx)
			return interval
		})
	})
}

// FreeSessionLockOn given a nil clock does not panic, and gives the lock back.
func TestFreeSessionLockOnANilClockGivesBackTheLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const key int64 = 7010
	conn := heldSessionLock(t, leasesOf(t, database), key)
	defer conn.Release()

	callWithNilClock(t, "FreeSessionLockOn", func() {
		if err := duty.FreeSessionLockOn(nil, conn, `select pg_advisory_unlock($1)`, key); err != nil {
			t.Fatalf("FreeSessionLockOn of a held lock: %v", err)
		}
	})
	if !t.Failed() {
		requireLockFree(t, database.Pool, key)
	}
}
