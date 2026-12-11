//go:build unix

package held_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// All eight route workers blocked only at materialization admission remain not started for
// waiting/lag/late reporting, keep their tries and next-try times unchanged past
// bus.RequestTimeout, and enter oldest-due-first once admitted while ReleaseMaterialization frees
// the slot before network publication finishes.
func TestHeldWorkersBlockedAtAdmissionRemainUnstartedAndAdmitOldestDueFirst(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(base)
	store := openHeld(t, rig.Rig, clk)

	const count = held.ConcurrentTriesPerRoute
	ids := make([]string, count)
	identities := make([]delivery.Identity, count)
	for i := range count {
		id := fmt.Sprintf("admit-%02d", i)
		ids[i] = id
		d := intaketest.Delivery(delivery.GitHub, id, nil)
		identities[i] = intaketest.Identity(t, d.Route, d.SenderID, d.Digest)
		created, err := store.Hold(t.Context(), d, held.ReasonRefused)
		require.NoError(t, err)
		require.True(t, created)
		require.NoError(t, store.SetNextTry(t.Context(), identities[i], base.Add(time.Duration(i)*time.Second)))
	}

	gate := admission.NewGate(admission.HeldGitHubLimit)
	gate.Pause()
	var admittedMu sync.Mutex
	var admittedOrder []string
	gate.SetObservers(nil, func(key string, _ int) {
		admittedMu.Lock()
		admittedOrder = append(admittedOrder, key)
		admittedMu.Unlock()
	})

	pubEntered := make(chan string, count)
	pubRelease := make(chan struct{})
	client, err := bus.Connect([]string{rig.URL}, bus.WithStreamMessageReads())
	require.NoError(t, err)
	t.Cleanup(client.Close)
	stateKV, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeStateBucket)
	require.NoError(t, err)
	l, err := lease.New(lease.Config{State: stateKV.Legacy(), Name: held.LeaseName, Holder: t.Name(), Term: held.LeaseTerm, Clock: clk})
	require.NoError(t, err)
	reg := metrics.New()
	timer, err := held.NewTimer(held.TimerConfig{
		Store:   store,
		Lease:   l,
		Clock:   clk,
		Logger:  slog.New(slog.NewJSONHandler(rig.Logs, nil)),
		Metrics: reg,
		Admit: func(ctx context.Context, route delivery.Route, due time.Time, key string) (held.Admission, error) {
			if route != delivery.GitHub {
				return nil, nil
			}
			return gate.Queue(ctx, due, key)
		},
		Publish: func(ctx context.Context, d delivery.Delivery) error {
			// Free materialization slot before blocking on network publication so all 8 workers can
			// still run Publish concurrently while materialization stays bounded to HeldGitHubLimit.
			held.ReleaseMaterialization(ctx)
			pubEntered <- d.SenderID
			select {
			case <-pubRelease:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	require.NoError(t, err)

	// Make all 8 due at base+8s and start the timer.
	clk.Set(base.Add(8 * time.Second))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- timer.Run(ctx) }()
	t.Cleanup(func() {
		gate.Resume()
		select {
		case <-pubRelease:
		default:
			close(pubRelease)
		}
		cancel()
		require.NoError(t, testwait.Receive(t, "admission timer stopped", done))
	})

	// All 8 workers reserve due records and block at admission.
	testwait.Until(t, "all 8 route workers queued at admission", func() (int, bool) {
		w := gate.Waiting()
		return w, w == count
	})
	require.Equal(t, 0, gate.Active())
	require.Len(t, timer.Waiting(delivery.GitHub), count, "admission-blocked records must still count as waiting")

	// Advance past bus.RequestTimeout (10s) while staying under 1 minute from the oldest due time.
	clk.Set(base.Add(bus.RequestTimeout + 15*time.Second))
	require.Len(t, timer.Waiting(delivery.GitHub), count, "records must remain unstarted past bus.RequestTimeout")
	require.Empty(t, pubEntered, "no attempt may reach Publish while blocked at admission")
	records, err := store.List(t.Context())
	require.NoError(t, err)
	require.Len(t, records, count)
	for i, r := range records {
		require.Zero(t, r.Tries, "record %s tries changed while blocked at admission", r.Delivery.SenderID)
		require.Equal(t, base.Add(time.Duration(i)*time.Second), r.NextTry, "record %s next_try changed while blocked at admission", r.Delivery.SenderID)
	}

	// Step past the 20s lease renewal and 30s refresh so the dispatcher arms the 1-minute late wake,
	// proving admission-blocked workers count as free for the 1-minute start threshold.
	clk.Set(base.Add(28 * time.Second))
	clk.AwaitArmedAt(t, "second lease renewal", base.Add(48*time.Second))
	clk.Set(base.Add(38 * time.Second))
	lateAt := base.Add(held.RetryLateThreshold + time.Nanosecond)
	clk.AwaitArmedAt(t, "late wake while all 8 workers are admission-blocked", lateAt)
	clk.Set(base.Add(48 * time.Second))
	clk.AwaitArmedAt(t, "third lease renewal", base.Add(68*time.Second))
	clk.Set(lateAt)
	lateLines := testwait.Until(t, "held retry late line while all 8 workers are admission-blocked", func() ([]map[string]any, bool) {
		lines := intaketest.LinesOf(t, rig.Logs, held.RetryLateLine)
		return lines, len(lines) > 0
	})
	require.Equal(t, float64(count), lateLines[0]["waiting"])

	// Resume admission: all 8 enter oldest-due-first, and releasing materialization before Publish
	// blocks allows all 8 workers to reach Publish concurrently.
	gate.Resume()
	for range count {
		testwait.Receive(t, "worker entered Publish", pubEntered)
	}
	close(pubRelease)
	testwait.Until(t, "all 8 records published and deleted", func() (int, bool) {
		keys := rig.HeldKeys(t)
		return len(keys), len(keys) == 0
	})

	wantOrder := make([]string, count)
	for i := range ids {
		wantOrder[i] = held.Key(identities[i])
	}
	admittedMu.Lock()
	gotOrder := slices.Clone(admittedOrder)
	admittedMu.Unlock()
	require.Equal(t, wantOrder, gotOrder, "admission must release waiters oldest-due-first")
	require.LessOrEqual(t, gate.Peak(), admission.HeldGitHubLimit)
	require.Equal(t, 0, gate.Active())
}

func TestANewOlderHeldClaimCannotDeadlockBehindYoungerGrantedTickets(t *testing.T) {
	rig := newHeldRig(t)
	proxy := testnats.StartProxy(t, rig.URL)
	clk := clocktest.New(time.Now().UTC())
	base := clk.Now()
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithStreamMessageReads())
	require.NoError(t, err)
	t.Cleanup(client.Close)
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	require.NoError(t, err)
	store, err := held.Open(kv, clk)
	require.NoError(t, err)
	state, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeStateBucket)
	require.NoError(t, err)
	l, err := lease.New(lease.Config{State: state.Legacy(), Name: held.LeaseName, Holder: t.Name(), Term: held.LeaseTerm, Clock: clk})
	require.NoError(t, err)
	gate := admission.NewGate(admission.HeldGitHubLimit)
	gate.Pause()
	var ids []string
	hold := func(id string, due time.Time) {
		d := intaketest.Delivery(delivery.GitHub, id, nil)
		created, err := store.Hold(t.Context(), d, held.ReasonRefused)
		require.NoError(t, err)
		require.True(t, created)
		require.NoError(t, store.SetNextTry(t.Context(), intaketest.Identity(t, d.Route, d.SenderID, d.Digest), due))
	}
	for i := range 4 {
		id := fmt.Sprintf("ticket-old-%02d", i)
		ids = append(ids, id)
		hold(id, base.Add(time.Duration(i)*time.Millisecond))
	}
	published := make(chan string, held.ConcurrentTriesPerRoute)
	timer, err := held.NewTimer(held.TimerConfig{
		Store: store, Lease: l, Clock: clk,
		Logger: slog.New(slog.NewJSONHandler(rig.Logs, nil)),
		Admit: func(ctx context.Context, _ delivery.Route, due time.Time, key string) (held.Admission, error) {
			return gate.Queue(ctx, due, key)
		},
		Publish: func(ctx context.Context, d delivery.Delivery) error {
			held.ReleaseMaterialization(ctx)
			published <- d.SenderID
			return nil
		},
	})
	require.NoError(t, err)
	clk.Set(base.Add(time.Second))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- timer.Run(ctx) }()
	t.Cleanup(func() {
		gate.Resume()
		cancel()
		require.NoError(t, testwait.Receive(t, "ticket timer joined", done))
	})
	testwait.Until(t, "four claims registered without blocking the dispatcher", func() (int, bool) {
		n := gate.Waiting()
		return n, n == len(ids)
	})
	oldest := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.IntakeHeldBucket,
		"$KV."+bus.IntakeHeldBucket+".github."+bus.SenderToken(ids[0])+`"`)
	defer oldest.Release()
	gate.Resume()
	testwait.Receive(t, "first claimed leader read paused", oldest.Held())
	require.Equal(t, admission.HeldGitHubLimit, gate.Active())
	const earlier = "ticket-new-earlier"
	hold(earlier, base.Add(-time.Second))
	oldest.Release()
	var got []string
	for range len(ids) + 1 {
		got = append(got, testwait.Receive(t, "every ticket publishes after earlier discovery", published))
	}
	want := append([]string{earlier}, ids...)
	slices.Sort(got)
	sortedWant := slices.Clone(want)
	slices.Sort(sortedWant)
	require.Equal(t, sortedWant, got, "every record publishes once despite returning unused younger grants")
	testwait.Until(t, "all ticket records deleted", func() (int, bool) {
		n := len(rig.HeldKeys(t))
		return n, n == 0
	})
	var starts []string
	for _, line := range intaketest.LinesOf(t, rig.Logs, "intake held try") {
		starts = append(starts, line["delivery"].(string))
	}
	require.Equal(t, want, starts, "newly discovered older work owns the next actual start")
	require.Zero(t, gate.Active())
	require.Zero(t, gate.Waiting())
	require.Equal(t, admission.HeldGitHubLimit, gate.Peak())
	t.Logf("actual post-leader start sequence with initially granted younger tickets: %v", starts)
}
