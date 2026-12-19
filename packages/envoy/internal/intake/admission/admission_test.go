package admission_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAdmissionAdmitsOldestDueFirstAndBoundsConcurrency(t *testing.T) {
	t.Parallel()
	g := admission.NewGate(2)
	g.Pause()

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	type req struct {
		key string
		due time.Time
	}
	requests := []req{
		{"late-small", base.Add(30 * time.Second)},
		{"oldest-large", base},
		{"mid-b", base.Add(10 * time.Second)},
		{"mid-a", base.Add(10 * time.Second)},
	}
	var mu sync.Mutex
	var admitted []string
	g.SetObservers(nil, func(key string, _ int) {
		mu.Lock()
		admitted = append(admitted, key)
		mu.Unlock()
	})

	releases := make(chan func(), len(requests))
	errs := make(chan error, len(requests))
	for _, r := range requests {
		go func(r req) {
			rel, err := g.Acquire(t.Context(), r.due, r.key)
			if err != nil {
				errs <- err
				return
			}
			releases <- rel
		}(r)
	}
	testwait.Until(t, "all four waiters queued", func() (int, bool) {
		w := g.Waiting()
		return w, w == len(requests)
	})
	require.Equal(t, 0, g.Active())

	g.Resume()
	testwait.Until(t, "first two admitted in oldest-due order", func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return len(admitted), len(admitted) == 2
	})
	require.Equal(t, 2, g.Active())
	mu.Lock()
	require.Equal(t, []string{"oldest-large", "mid-a"}, slices.Clone(admitted))
	mu.Unlock()

	// Release first two; remaining two must enter in (due, key) order.
	(<-releases)()
	(<-releases)()
	testwait.Until(t, "remaining two admitted", func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return len(admitted), len(admitted) == 4
	})
	(<-releases)()
	(<-releases)()
	require.Equal(t, 0, g.Active())
	require.Equal(t, 2, g.Peak())
	mu.Lock()
	require.Equal(t, []string{"oldest-large", "mid-a", "mid-b", "late-small"}, admitted)
	mu.Unlock()
	select {
	case err := <-errs:
		t.Fatalf("unexpected acquire error: %v", err)
	default:
	}
}

func TestAdmissionCancellationDoesNotLeakSlotsAndIsolatesRoutesAndStages(t *testing.T) {
	t.Parallel()
	l := admission.New()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Saturate GitHub incoming.
	var rels []func()
	for i := range admission.IncomingGitHubLimit {
		rel, err := l.Acquire(t.Context(), delivery.GitHub, admission.Incoming, now, "gh-"+string(rune('a'+i)))
		require.NoError(t, err)
		rels = append(rels, rel)
	}
	// Cancel a queued GitHub incoming waiter.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := l.Acquire(ctx, delivery.GitHub, admission.Incoming, now.Add(time.Second), "gh-canceled")
		done <- err
	}()
	testwait.Until(t, "canceled waiter queued", func() (int, bool) {
		w := l.Gate(delivery.GitHub, admission.Incoming).Waiting()
		return w, w == 1
	})
	cancel()
	require.ErrorIs(t, testwait.Receive(t, "canceled acquire", done), context.Canceled)
	require.Equal(t, 0, l.Gate(delivery.GitHub, admission.Incoming).Waiting())

	// Slack incoming and GitHub held remain immediately available while GitHub incoming is full.
	slackRel, err := l.Acquire(t.Context(), delivery.Slack, admission.Incoming, now, "sl-1")
	require.NoError(t, err)
	defer slackRel()
	heldRel, err := l.Acquire(t.Context(), delivery.GitHub, admission.Held, now, "gh-held-1")
	require.NoError(t, err)
	defer heldRel()

	// Release idempotently and verify full capacity is restored.
	for _, rel := range rels {
		rel()
		rel()
	}
	require.Equal(t, 0, l.Gate(delivery.GitHub, admission.Incoming).Active())
	rel, err := l.Acquire(t.Context(), delivery.GitHub, admission.Incoming, now, "gh-after")
	require.NoError(t, err)
	rel()
}

func TestAdmissionTicketsQueueCancelAndReleaseExactlyOnce(t *testing.T) {
	t.Parallel()
	base := time.Unix(1, 0)
	t.Run("queued cancellation", func(t *testing.T) {
		g := admission.NewGate(1)
		g.Pause()
		ctx, cancel := context.WithCancel(t.Context())
		first, err := g.Queue(ctx, base, "first")
		require.NoError(t, err)
		second, err := g.Queue(t.Context(), base.Add(time.Second), "second")
		require.NoError(t, err)
		defer second.Cancel()
		require.Equal(t, 2, g.Waiting(), "registration must not block")
		cancel()
		release, err := first.Wait(ctx)
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, release)
		first.Cancel()
		require.Equal(t, 1, g.Waiting())
		g.Resume()
		release, err = second.Wait(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, g.Active())
		release()
		release()
		second.Cancel()
		require.Zero(t, g.Active())
	})
	t.Run("cancellation after grant cannot release a successor", func(t *testing.T) {
		g := admission.NewGate(1)
		ctx, cancel := context.WithCancel(t.Context())
		first, err := g.Queue(ctx, base, "first")
		require.NoError(t, err)
		require.Equal(t, 1, g.Active())
		cancel()
		_, err = first.Wait(ctx)
		require.ErrorIs(t, err, context.Canceled)
		require.Zero(t, g.Active())
		second, err := g.Queue(t.Context(), base, "successor")
		require.NoError(t, err)
		defer second.Cancel()
		release, err := second.Wait(t.Context())
		require.NoError(t, err)
		first.Cancel()
		require.Equal(t, 1, g.Active())
		release()
		release()
		require.Zero(t, g.Active())
	})
	t.Run("returning a younger grant frees an older ticket", func(t *testing.T) {
		g := admission.NewGate(1)
		younger, err := g.Queue(t.Context(), base.Add(time.Second), "younger")
		require.NoError(t, err)
		older, err := g.Queue(t.Context(), base, "newly-discovered-older")
		require.NoError(t, err)
		defer older.Cancel()
		require.Equal(t, 1, g.Waiting())
		younger.Cancel()
		testwait.Receive(t, "older ticket can acquire the unused younger slot", older.Ready())
		release, err := older.Wait(t.Context())
		require.NoError(t, err)
		younger.Cancel()
		require.Equal(t, 1, g.Active())
		release()
		require.Zero(t, g.Active())
		require.Zero(t, g.Waiting())
	})
}
