//go:build unix

package lease_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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
	raw := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.IntakeStateBucket, Storage: nats.FileStorage})
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	watchKV, err := js.KeyValue(t.Context(), bus.IntakeStateBucket)
	require.NoError(t, err)
	state := bus.NewKeyValue(raw, watchKV, js)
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

// renewalGet holds only the second Get, after Run has acquired a real NATS
// lease. The test decides whether the renewal or work completes first.
type renewalGet struct {
	nats.KeyValue
	reads    atomic.Int64
	entered  chan struct{}
	release  chan struct{}
	returned chan struct{}
	unblock  sync.Once
	err      error
}

func (s *renewalGet) Get(key string) (nats.KeyValueEntry, error) {
	if s.reads.Add(1) != 2 {
		return s.KeyValue.Get(key)
	}
	close(s.entered)
	<-s.release
	defer close(s.returned)
	if s.err != nil {
		return nil, s.err
	}
	return s.KeyValue.Get(key)
}

// leaseOver is the "first" lease over a new state bucket, read and written through the handles
// legacy and watch make of the bucket's legacy and jetstream ones.
func leaseOver(t *testing.T, legacy func(nats.KeyValue) nats.KeyValue, watch func(jetstream.KeyValue) jetstream.KeyValue) (*clocktest.Fake, *lease.Lease) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	kv := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.IntakeStateBucket, Storage: nats.FileStorage})
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	watchKV, err := js.KeyValue(t.Context(), bus.IntakeStateBucket)
	require.NoError(t, err)
	clk := clocktest.New(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	held, err := lease.New(lease.Config{State: bus.NewKeyValue(legacy(kv), watch(watchKV), js), Name: "sweep.app.example", Holder: "first", Term: time.Minute, Clock: clk})
	require.NoError(t, err)
	return clk, held
}

func blockedRenewal(t *testing.T, renewalErr error) (*clocktest.Fake, *lease.Lease, *renewalGet) {
	t.Helper()
	state := &renewalGet{entered: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{}), err: renewalErr}
	t.Cleanup(func() { state.unblock.Do(func() { close(state.release) }) })
	clk, held := leaseOver(t, func(kv nats.KeyValue) nats.KeyValue { state.KeyValue = kv; return state }, func(kv jetstream.KeyValue) jetstream.KeyValue { return kv })
	return clk, held, state
}

// renewalWrite holds the renewal's write, the first update through the bucket's jetstream handle
// (bus.KeyValue.UpdateWithin; the take before it creates the lease), in flight. It answers err once
// release closes, and otherwise its context's end once that context ends, as nats.go's request
// does when the context the bus sends it under ends.
type renewalWrite struct {
	jetstream.KeyValue
	updates atomic.Int64
	entered chan struct{}
	release chan struct{}
	err     error
}

func (w *renewalWrite) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if w.updates.Add(1) != 1 {
		return w.KeyValue.Update(ctx, key, value, revision)
	}
	close(w.entered)
	select {
	case <-w.release:
		return 0, w.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func heldRenewalWrite(t *testing.T, answer error) (*clocktest.Fake, *lease.Lease, *renewalWrite) {
	t.Helper()
	write := &renewalWrite{entered: make(chan struct{}), release: make(chan struct{}), err: answer}
	clk, held := leaseOver(t, func(kv nats.KeyValue) nats.KeyValue { return kv }, func(kv jetstream.KeyValue) jetstream.KeyValue { write.KeyValue = kv; return write })
	return clk, held, write
}

// runToRenewal runs work under held, on a goroutine of its own, and moves clk to work's first
// renewal. Work returns workErr once finish closes or its context ends; done carries Run's result,
// with an error of its own beside it when work took no lease.
func runToRenewal(t *testing.T, ctx context.Context, clk *clocktest.Fake, held *lease.Lease, workErr error) (chan struct{}, chan error) {
	t.Helper()
	started, finish := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		taken, err := held.Run(ctx, func(ctx context.Context) error {
			close(started)
			select {
			case <-finish:
			case <-ctx.Done():
			}
			return workErr
		})
		if !taken {
			err = errors.Join(err, errors.New("work took no lease"))
		}
		done <- err
	}()
	testwait.Receive(t, "work entered under the lease", started)
	next := clk.Now().Add(time.Minute / 3)
	clk.AwaitArmedAt(t, "the renewal", next)
	clk.Set(next)
	return finish, done
}

// Completion, work returning, cancels the renewal in flight and adds nothing to work's result,
// whether the renewal is reading the lease or writing it. A write that completion cancels answers
// context.Canceled, which Bounded can hand on as the write's answer rather than as the end of its
// wait. The renewal write's own answer, given while work still runs, is a renewal failure, and Run
// returns it, context.Canceled among them.
func TestLeaseCompletionDoesNotManufactureRenewalFailure(t *testing.T) {
	t.Parallel()
	workErr := errors.New("work failed")
	storageErr := errors.New("renewal storage failed")
	for _, row := range []struct {
		name   string
		work   error
		cancel bool
		// write holds the renewal's write in flight, and its read otherwise.
		write bool
		// answer is the held write's own answer, given while work still runs.
		answer error
	}{
		{name: "successful work"},
		{name: "failed work", work: workErr},
		{name: "caller cancellation", cancel: true},
		{name: "caller cancellation and failed work", work: workErr, cancel: true},
		{name: "successful work during the renewal write", write: true},
		{name: "failed work during the renewal write", work: workErr, write: true},
		{name: "caller cancellation during the renewal write", cancel: true, write: true},
		{name: "caller cancellation and failed work during the renewal write", work: workErr, cancel: true, write: true},
		{name: "the renewal write's own cancellation answer", write: true, answer: context.Canceled},
		{name: "the renewal write's own storage failure beside failed work", work: workErr, write: true, answer: storageErr},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// Run's context carries the test's give-up deadline, so the bus sends the renewal write
			// under a context of its own derived from Run's (writtenWithin): completion ends it just
			// after the context Bounded waits on, and the write's answer can be ready before Bounded
			// reads the end of its wait.
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var err error
			if row.write {
				clk, held, write := heldRenewalWrite(t, row.answer)
				finish, done := runToRenewal(t, ctx, clk, held, row.work)
				testwait.Receive(t, "the renewal write is in flight", write.entered)
				if row.answer != nil {
					close(write.release)
					err = testwait.Receive(t, "the renewal write's own answer cancels work and Run returns", done)
					require.ErrorIs(t, err, row.answer, "completion hid the renewal write's own answer")
					if row.work != nil {
						require.ErrorIs(t, err, row.work, "renewal failure discarded the work error")
					}
					return
				}
				if row.cancel {
					cancel()
				}
				close(finish)
				err = testwait.Receive(t, "Run returns once completion ends the renewal write", done)
			} else {
				clk, held, state := blockedRenewal(t, nil)
				finish, done := runToRenewal(t, ctx, clk, held, row.work)
				testwait.Receive(t, "the renewal Get is blocked", state.entered)
				if row.cancel {
					cancel()
				}
				close(finish)
				err = testwait.Receive(t, "Run returns while the renewal Get remains blocked", done)
				state.unblock.Do(func() { close(state.release) })
				testwait.Receive(t, "the abandoned Get returns", state.returned)
			}
			if row.work != nil {
				require.ErrorIs(t, err, row.work)
			}
			if row.cancel {
				require.ErrorIs(t, err, context.Canceled, "caller cancellation was hidden as completion")
			} else if row.work == nil {
				require.NoError(t, err, "successful work manufactured a renewal failure")
			} else {
				require.Equal(t, row.work.Error(), err.Error(), "work completion added an unrelated renewal failure")
			}
		})
	}
}

func TestLeaseCompletionPreservesConcurrentRenewalFailure(t *testing.T) {
	t.Parallel()
	workErr := errors.New("work failed")
	storageErr := errors.New("renewal storage failed")
	for _, renewalErr := range []error{storageErr, context.Canceled, errors.Join(storageErr, context.Canceled)} {
		for _, failedWork := range []bool{false, true} {
			t.Run(fmt.Sprintf("%v/failed work=%t", renewalErr, failedWork), func(t *testing.T) {
				t.Parallel()
				clk, held, state := blockedRenewal(t, renewalErr)
				started := make(chan struct{})
				done := make(chan error, 1)
				go func() {
					_, err := held.Run(t.Context(), func(ctx context.Context) error {
						close(started)
						<-ctx.Done()
						if failedWork {
							return workErr
						}
						return nil
					})
					done <- err
				}()
				testwait.Receive(t, "work entered under the lease", started)
				next := clk.Now().Add(time.Minute / 3)
				clk.AwaitArmedAt(t, "the renewal", next)
				clk.Set(next)
				testwait.Receive(t, "the renewal Get is blocked", state.entered)
				state.unblock.Do(func() { close(state.release) })
				testwait.Receive(t, "the renewal Get returns its real error", state.returned)
				err := testwait.Receive(t, "renewal failure cancels work and Run returns", done)
				require.ErrorIs(t, err, renewalErr, "completion discarded a real renewal answer")
				if failedWork {
					require.ErrorIs(t, err, workErr, "renewal failure discarded the work error")
				}
			})
		}
	}
}
