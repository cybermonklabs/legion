//go:build unix

package lease_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

func leases(t *testing.T) (*clocktest.Fake, *lease.Lease, *lease.Lease) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	state := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.IntakeStateBucket, Storage: nats.FileStorage})
	clk := clocktest.New(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	makeLease := func(holder string) *lease.Lease {
		l, err := lease.New(lease.Config{State: state, Name: "sweep.app.example", Holder: holder, Term: time.Minute, Clock: clk})
		require.NoError(t, err)
		return l
	}
	return clk, makeLease("first"), makeLease("second")
}

func TestALeaseWhoseHolderDiedEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	clk, first, second := leases(t)
	taken, err := first.Take(t.Context())
	require.NoError(t, err)
	require.True(t, taken)
	clk.Advance(time.Minute - time.Nanosecond)
	taken, err = second.Take(t.Context())
	require.NoError(t, err)
	require.False(t, taken)
	clk.Advance(time.Nanosecond)
	taken, err = second.Take(t.Context())
	require.NoError(t, err)
	require.True(t, taken, "a dead holder kept the lease at its deadline")
	taken, err = first.Take(t.Context())
	require.NoError(t, err)
	require.False(t, taken, "the dead holder renewed over its successor")
}

// This proves the lease half. The sweep must also cancel an in-flight GitHub call
// on lease loss, and make no call at all without a live lease.
func TestTwoProcessesNeverSweepOneHookAtOnce(t *testing.T) {
	t.Parallel()
	clk, first, second := leases(t)
	taken, err := first.Take(t.Context())
	require.NoError(t, err)
	require.True(t, taken)
	taken, err = second.Take(t.Context())
	require.NoError(t, err)
	require.False(t, taken, "a second live holder entered the same loop")
	require.NoError(t, first.Release(t.Context()))
	for round := range 20 {
		var wg sync.WaitGroup
		results := make(chan bool, 2)
		errs := make(chan error, 2)
		for _, l := range []*lease.Lease{first, second} {
			wg.Go(func() { taken, err := l.Take(t.Context()); results <- taken; errs <- err })
		}
		wg.Wait()
		require.NoError(t, <-errs)
		require.NoError(t, <-errs)
		a, b := <-results, <-results
		require.NotEqual(t, a, b, "round %d had zero or two holders", round)
		clk.Advance(time.Minute / 2)
	}
	require.NoError(t, first.Release(t.Context()))
	require.NoError(t, second.Release(t.Context()))
	taken, err = first.Take(t.Context())
	require.NoError(t, err)
	require.True(t, taken, "release left the lease held")
	t.Run("work renews before the deadline and stops on a missed renewal", func(t *testing.T) {
		clk, first, second := leases(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		entered := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := first.Run(ctx, func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() })
			done <- err
		}()
		testwait.Receive(t, "leased work entered", entered)
		for range 3 {
			next := clk.Now().Add(time.Minute / 3)
			clk.AwaitArmedAt(t, "renewal", next)
			clk.Set(next)
			clk.AwaitArmedAt(t, "next renewal after the CAS", next.Add(time.Minute/3))
			taken, err := second.Take(t.Context())
			require.NoError(t, err)
			require.False(t, taken, "work's live lease was not renewed")
		}
		clk.Advance(time.Minute)
		require.True(t, errors.Is(testwait.Receive(t, "work canceled at its deadline", done), context.Canceled))
		taken, err := second.Take(t.Context())
		require.NoError(t, err)
		require.True(t, taken)
	})
}
