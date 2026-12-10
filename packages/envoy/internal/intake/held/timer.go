package held

import (
	"container/heap"
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/metrics"
)

// ErrBodyAbsent is a held delivery whose object no longer exists. It is removed
// rather than retried; the processor logs and counts it separately.
var ErrBodyAbsent = errors.New("held delivery body absent")

// ConcurrentTriesPerRoute bounds the running timer's publication attempts on
// each route. Its scheduling and complete listings do not use these slots.
const ConcurrentTriesPerRoute = 8

// Complete reads run twice a minute, independently of publication slots.
const refreshInterval = time.Minute / 2

// TimerConfig describes one process's timer. Publish is the processor's same
// mapping and publication path, with no durable acknowledgement or re-hold.
type TimerConfig struct {
	Store        *Store
	Lease        *lease.Lease
	Publish      func(context.Context, delivery.Delivery) error
	DeleteObject func(context.Context, string) error
	Processed    func(delivery.Delivery)
	Clock        clock.Clock
	Logger       *slog.Logger
	Metrics      *metrics.Registry
}

type Timer struct {
	config    TimerConfig
	mu        sync.Mutex
	lastScan  time.Time
	wasLeased bool

	lagMu         sync.Mutex
	oldestWaiting map[delivery.Route]time.Time
	pending       map[delivery.Route][]storedRecord
	late          map[delivery.Route]bool
}

func NewTimer(config TimerConfig) (*Timer, error) {
	if config.Store == nil || config.Lease == nil || config.Publish == nil {
		return nil, errors.New("intake held: store, lease and publisher are required")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	if config.Metrics == nil {
		config.Metrics = metrics.New()
	}
	t := &Timer{
		config:        config,
		oldestWaiting: make(map[delivery.Route]time.Time),
		pending:       make(map[delivery.Route][]storedRecord),
		late:          make(map[delivery.Route]bool),
	}
	config.Metrics.NewGaugeSetFunc(HeldMetric, "Held deliveries by route and refusal reason.", config.Store.samples)
	config.Metrics.NewGaugeSetFunc(RetryLagMetric, "Age in whole seconds of the oldest due, not-started held record per route; 0 when none waits.", t.lagSamples)
	return t, nil
}

// Waiting returns the due, not-started records queued on route at the timer's
// clock, in due order. It reads the scheduler's last snapshot without blocking
// on active publications or scans.
func (t *Timer) Waiting(route delivery.Route) []Record {
	now := t.config.Clock.Now()
	var due recordQueue
	t.lagMu.Lock()
	for _, r := range t.pending[route] {
		if !r.NextTry.After(now) {
			due = append(due, r)
		}
	}
	t.lagMu.Unlock()
	sort.Sort(due)
	return publicRecords(due)
}

func (t *Timer) lagSamples() []metrics.GaugeSample {
	now := t.config.Clock.Now()
	t.lagMu.Lock()
	defer t.lagMu.Unlock()
	routes := delivery.Routes()
	samples := make([]metrics.GaugeSample, 0, len(routes))
	for _, route := range routes {
		var lag int64
		if oldest := t.oldestWaiting[route]; !oldest.IsZero() && now.After(oldest) {
			lag = int64(now.Sub(oldest) / time.Second)
		}
		samples = append(samples, metrics.GaugeSample{
			Labels: [][2]string{{"route", string(route)}},
			Value:  lag,
		})
	}
	return samples
}

// observeLag snapshots each route's queue for the gauge and Waiting, and logs
// RetryLateLine once when a route's lag first passes RetryLateThreshold; the
// line is armed again only once the lag is back under it. While every worker of
// a route is busy, it returns the moment that route's lag will pass the
// threshold, so the scheduler wakes to log it then.
func (t *Timer) observeLag(now time.Time, lanes map[delivery.Route]*tryLane) time.Time {
	var wakeLate time.Time
	type lateEvent struct {
		route   delivery.Route
		lag     time.Duration
		waiting int
	}
	var alerts []lateEvent
	t.lagMu.Lock()
	for _, route := range delivery.Routes() {
		lane := lanes[route]
		if lane == nil || len(lane.pending) == 0 {
			delete(t.oldestWaiting, route)
			delete(t.pending, route)
			t.late[route] = false
			continue
		}
		oldest := lane.pending[0].NextTry
		t.oldestWaiting[route] = oldest
		// Heap order is enough here; Waiting sorts the due part of its own copy.
		t.pending[route] = append(t.pending[route][:0], lane.pending...)
		waiting := 0
		for _, r := range lane.pending {
			if !r.NextTry.After(now) {
				waiting++
			}
		}
		var lag time.Duration
		if waiting > 0 {
			lag = now.Sub(oldest)
		}
		switch {
		case lag > RetryLateThreshold:
			if !t.late[route] {
				t.late[route] = true
				alerts = append(alerts, lateEvent{route: route, lag: lag, waiting: waiting})
			}
		case lag < RetryLateThreshold:
			t.late[route] = false
		}
		if lane.active == ConcurrentTriesPerRoute && !t.late[route] {
			lateAt := oldest.Add(RetryLateThreshold + time.Nanosecond)
			if wakeLate.IsZero() || lateAt.Before(wakeLate) {
				wakeLate = lateAt
			}
		}
	}
	t.lagMu.Unlock()
	for _, a := range alerts {
		t.config.Logger.Error(RetryLateLine,
			slog.String("route", string(a.route)),
			slog.Float64("lag_seconds", a.lag.Seconds()),
			slog.Int("waiting", a.waiting),
		)
	}
	return wakeLate
}

func (t *Timer) clearLag() {
	t.lagMu.Lock()
	clear(t.oldestWaiting)
	clear(t.pending)
	t.lagMu.Unlock()
}

type Report struct {
	Leased    bool
	Tried     int
	Published int
}

func (t *Timer) refresh(ctx context.Context, force bool) error {
	now := t.config.Clock.Now()
	if !force && !t.lastScan.IsZero() && now.Before(t.lastScan.Add(refreshInterval)) {
		return nil
	}
	if _, err := t.config.Store.List(ctx); err != nil {
		return err
	}
	t.lastScan = now
	return nil
}

// Pass is an explicit, finite pass over the currently due records. Its route
// workers remain separate. Run uses a persistent scheduler instead: it must
// refresh the set even while publication attempts from an earlier read run.
func (t *Timer) Pass(ctx context.Context) (Report, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var report Report
	leased, err := t.config.Lease.Run(ctx, func(ctx context.Context) error {
		if err := t.refresh(ctx, !t.wasLeased); err != nil {
			return err
		}
		records := t.config.Store.snapshot()
		var wg sync.WaitGroup
		type result struct {
			tried, published int
			err              error
		}
		results := make(chan result, len(delivery.Routes()))
		for _, route := range delivery.Routes() {
			wg.Go(func() {
				var done result
				for _, r := range records {
					if r.Delivery.Route != route {
						continue
					}
					if r.NextTry.After(t.config.Clock.Now()) {
						break
					}
					if ctx.Err() != nil {
						done.err = ctx.Err()
						break
					}
					done.tried++
					t.logTry(r)
					published, err := t.try(ctx, r)
					if published {
						done.published++
					}
					done.err = errors.Join(done.err, err)
				}
				results <- done
			})
		}
		wg.Wait()
		close(results)
		var err error
		for done := range results {
			report.Tried += done.tried
			report.Published += done.published
			err = errors.Join(err, done.err)
		}
		return err
	})
	report.Leased = leased
	if !leased {
		err = errors.Join(err, t.refresh(ctx, false))
	}
	t.wasLeased = leased && err == nil
	return report, err
}

func (t *Timer) logTry(r storedRecord) {
	t.config.Logger.Info("intake held try", "delivery", r.Delivery.SenderID, "route", string(r.Delivery.Route), "reason", r.Reason, "tries", r.Tries+1)
}

// try is shared by the finite pass and the running scheduler. Only publication
// consumes its attempt deadline; persisting its result uses the live lease's
// context. A lease lost during publication writes no retry or delete afterward.
func (t *Timer) try(ctx context.Context, r storedRecord) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	attempt, cancel := t.config.Clock.WithTimeout(ctx, bus.RequestTimeout)
	err := t.config.Publish(attempt, r.Delivery)
	if err == nil {
		err = attempt.Err()
	}
	cancel()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil && !errors.Is(err, ErrBodyAbsent) {
		return false, t.config.Store.retry(ctx, r.key, r)
	}
	absent := errors.Is(err, ErrBodyAbsent)
	if err := t.config.Store.remove(ctx, r.key, r.revision); err != nil {
		return false, err
	}
	// Drop the reference before purging its body. If the purge fails, the
	// reclaim can collect the now-unreferenced object later.
	if !absent && r.Delivery.Object != "" && t.config.DeleteObject != nil {
		if err := t.config.DeleteObject(ctx, r.Delivery.Object); err != nil {
			t.config.Logger.Warn("intake held object delete failed", "delivery", r.Delivery.SenderID, "object", r.Delivery.Object, "error", err.Error())
		}
	}
	if absent {
		return false, nil
	}
	if t.config.Processed != nil {
		t.config.Processed(r.Delivery)
	}
	return true, nil
}

// recordQueue orders pending attempts by their own next-try times. Jobs already
// dispatched are absent from this heap and from subsequent refreshes of it.
type recordQueue []storedRecord

func (q recordQueue) Len() int { return len(q) }
func (q recordQueue) Less(i, j int) bool {
	if !q[i].NextTry.Equal(q[j].NextTry) {
		return q[i].NextTry.Before(q[j].NextTry)
	}
	return q[i].key < q[j].key
}
func (q recordQueue) Swap(i, j int)   { q[i], q[j] = q[j], q[i] }
func (q *recordQueue) Push(value any) { *q = append(*q, value.(storedRecord)) }
func (q *recordQueue) Pop() any {
	last := len(*q) - 1
	r := (*q)[last]
	(*q)[last] = storedRecord{}
	*q = (*q)[:last]
	return r
}

type tryLane struct {
	jobs    chan storedRecord
	pending recordQueue
	active  int
}

type tryResult struct {
	key   string
	route delivery.Route
	err   error
}

// runLeased owns a fixed worker pool and its due queues for one uninterrupted
// lease. The main goroutine performs complete reads and dispatches due records;
// it never waits for a publication. Completions update only their own queue key.
func (t *Timer) runLeased(ctx context.Context) error {
	if err := t.refresh(ctx, true); err != nil {
		return err
	}
	working, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	defer t.clearLag()
	lanes := make(map[delivery.Route]*tryLane)
	results := make(chan tryResult, len(delivery.Routes())*ConcurrentTriesPerRoute)
	for _, route := range delivery.Routes() {
		lane := &tryLane{jobs: make(chan storedRecord, ConcurrentTriesPerRoute)}
		lanes[route] = lane
		for range ConcurrentTriesPerRoute {
			workers.Go(func() {
				for {
					select {
					case <-working.Done():
						return
					case r := <-lane.jobs:
						_, err := t.try(working, r)
						select {
						case results <- tryResult{key: r.key, route: route, err: err}:
						case <-working.Done():
							return
						}
					}
				}
			})
		}
	}
	inFlight := make(map[string]struct{})
	rebuild := func() {
		for _, lane := range lanes {
			clear(lane.pending)
			lane.pending = lane.pending[:0]
		}
		for _, r := range t.config.Store.snapshot() {
			if _, busy := inFlight[r.key]; !busy {
				lane := lanes[r.Delivery.Route]
				lane.pending = append(lane.pending, r)
			}
		}
		for _, lane := range lanes {
			heap.Init(&lane.pending)
		}
	}
	rebuild()
	for ctx.Err() == nil {
		if !t.config.Clock.Now().Before(t.lastScan.Add(refreshInterval)) {
			if err := t.refresh(ctx, true); err != nil {
				return err
			}
			rebuild()
		}
		now := t.config.Clock.Now()
		wakeAt := t.lastScan.Add(refreshInterval)
		for {
			var next *tryLane
			for _, lane := range lanes {
				if lane.active == ConcurrentTriesPerRoute || len(lane.pending) == 0 {
					continue
				}
				if lane.pending[0].NextTry.After(now) {
					if lane.pending[0].NextTry.Before(wakeAt) {
						wakeAt = lane.pending[0].NextTry
					}
					continue
				}
				if next == nil || lane.pending[0].NextTry.Before(next.pending[0].NextTry) ||
					(lane.pending[0].NextTry.Equal(next.pending[0].NextTry) && lane.pending[0].key < next.pending[0].key) {
					next = lane
				}
			}
			if next == nil {
				break
			}
			r := heap.Pop(&next.pending).(storedRecord)
			inFlight[r.key] = struct{}{}
			next.active++
			t.logTry(r)
			next.jobs <- r // active bounds both running and queued jobs.
		}
		if wakeLate := t.observeLag(now, lanes); !wakeLate.IsZero() && wakeLate.Before(wakeAt) {
			wakeAt = wakeLate
		}
		wake := t.config.Clock.NewTimer(max(0, wakeAt.Sub(t.config.Clock.Now())))
		select {
		case <-ctx.Done():
			wake.Stop()
			return nil
		case <-t.config.Store.wake:
			wake.Stop()
			rebuild()
		case result := <-results:
			wake.Stop()
			delete(inFlight, result.key)
			lane := lanes[result.route]
			lane.active--
			if result.err != nil {
				return result.err
			}
			if r, live := t.config.Store.current(result.key); live {
				heap.Push(&lane.pending, r)
			}
		case <-wake.C():
		}
	}
	return nil
}

// Run keeps complete refreshes independent of the bounded publication workers.
// The lease covers the scheduler and all workers, and loss cancels every attempt
// before the worker pool is joined. No later lease uses the old due queues.
func (t *Timer) Run(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	defer func() {
		releasing, cancel := context.WithTimeout(context.Background(), bus.RequestTimeout)
		defer cancel()
		if err := t.config.Lease.Release(releasing); err != nil {
			t.config.Logger.Warn("intake held lease release failed", "error", err.Error())
		}
	}()
	for ctx.Err() == nil {
		leased, err := t.config.Lease.Run(ctx, t.runLeased)
		if ctx.Err() != nil {
			return nil
		}
		if !leased {
			err = errors.Join(err, t.refresh(ctx, false))
		}
		if err != nil {
			t.config.Logger.Warn("intake held run failed", "error", err.Error())
		}
		if t.config.Clock.Sleep(ctx, LeaseTerm/3) != nil {
			return nil
		}
	}
	return nil
}
