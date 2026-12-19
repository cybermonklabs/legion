package held

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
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
const refreshInterval = time.Minute / 2

// Admission is one registered materialization slot. Its readiness is not an
// attempt start. Wait returns an idempotent release; Cancel also removes a
// queued ticket or returns a granted slot when the serving lease ends.
type Admission interface {
	Ready() <-chan struct{}
	Wait(context.Context) (func(), error)
	Cancel()
}

// AdmitFunc registers without blocking, so all eight bounded claims can wait
// while the route dispatcher continues observing lag and lease cancellation.
type AdmitFunc func(ctx context.Context, route delivery.Route, due time.Time, key string) (Admission, error)

type releaseKey struct{}

// ReleaseMaterialization frees the held attempt's materialization slot early once the body has
// been read and mapped, before network publication, so all route workers may publish concurrently
// while raw-body and decode materialization remain bounded. Calling it without a slot is a no-op.
func ReleaseMaterialization(ctx context.Context) {
	if release, ok := ctx.Value(releaseKey{}).(func()); ok && release != nil {
		release()
	}
}

// TimerConfig describes one process's timer. Publish is the processor's same
// mapping and publication path, with no durable acknowledgement or re-hold.
type TimerConfig struct {
	Store        *Store
	Lease        *lease.Lease
	Publish      func(context.Context, delivery.Delivery) error
	Admit        AdmitFunc
	DeleteObject func(context.Context, string) error
	Processed    func(delivery.Delivery)
	Clock        clock.Clock
	Logger       *slog.Logger
	Metrics      *metrics.Registry
}
type Timer struct {
	config         TimerConfig
	mu             sync.Mutex
	lastScan       [2]time.Time
	completedScans [2]atomic.Uint64
	lastScanStart  [2]atomic.Int64
	lastScanEnd    [2]atomic.Int64
	wasLeased      bool
	owner          atomic.Uint64
	late           [2]bool // one dispatcher per route; reset only after both have joined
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
	t := &Timer{config: config}
	config.Metrics.NewGaugeSetFunc(HeldMetric, "Held deliveries by route and refusal reason.", config.Store.samples)
	config.Metrics.NewGaugeSetFunc(RetryLagMetric, "Age in whole seconds of the oldest due, not-started held record per route; 0 when none waits.", t.lagSamples)
	return t, nil
}

// Waiting returns due, not-started keys in exact due order. It reads the ONE
// scheduling index, not a retained diagnostic snapshot, and performs no I/O.
// Full sender IDs and record fields remain available from Store.List.
func (t *Timer) Waiting(route delivery.Route) []WaitingRecord {
	if routeNumber(route) == 0 {
		return nil
	}
	return t.config.Store.waiting(t.owner.Load(), routeNumber(route), t.config.Clock.Now())
}
func (t *Timer) lagSamples() []metrics.GaugeSample {
	now := t.config.Clock.Now()
	samples := make([]metrics.GaugeSample, 0, 2)
	for _, route := range delivery.Routes() {
		var lag int64
		if oldest, ok := t.config.Store.oldest(t.owner.Load(), routeNumber(route), now); ok && now.After(oldest) {
			lag = int64(now.Sub(oldest) / time.Second)
		}
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"route", string(route)}}, Value: lag})
	}
	return samples
}

// No population-sized queue copy is needed for lag. Count due entries only
// when emitting a late line; normal samples use the heap root and fixed claims.
func (t *Timer) observeLag(route uint8, now time.Time) time.Time {
	oldest, ok := t.config.Store.oldest(t.owner.Load(), route, now)
	if !ok {
		t.late[route-1] = false
		return time.Time{}
	}
	lag := now.Sub(oldest)
	switch {
	case lag > RetryLateThreshold:
		if !t.late[route-1] {
			t.late[route-1] = true
			t.config.Logger.Error(RetryLateLine, slog.String("route", string(routeName(route))), slog.Float64("lag_seconds", lag.Seconds()),
				slog.Int("waiting", t.config.Store.waitingCount(t.owner.Load(), route, now)))
		}
	case lag < RetryLateThreshold:
		t.late[route-1] = false
	}
	if !t.late[route-1] {
		return oldest.Add(RetryLateThreshold + time.Nanosecond)
	}
	return time.Time{}
}

type Report struct {
	Leased           bool
	Tried, Published int
}

func (t *Timer) refreshRoute(ctx context.Context, route uint8, force bool) error {
	now := t.config.Clock.Now()
	if !force && !t.lastScan[route-1].IsZero() && now.Before(t.lastScan[route-1].Add(refreshInterval)) {
		return nil
	}
	started := time.Now()
	if err := t.config.Store.refreshRoute(ctx, route); err != nil {
		return err
	}
	ended := time.Now()
	t.lastScan[route-1] = now
	t.lastScanStart[route-1].Store(started.UnixNano())
	t.lastScanEnd[route-1].Store(ended.UnixNano())
	t.completedScans[route-1].Add(1)
	return nil
}
func (t *Timer) refresh(ctx context.Context, force bool) error {
	var wg sync.WaitGroup
	var errs [2]error
	for route := uint8(1); route <= 2; route++ {
		wg.Go(func() { errs[route-1] = t.refreshRoute(ctx, route, force) })
	}
	wg.Wait()
	return errors.Join(errs[:]...)
}

// Pass is a finite, due-ordered pass, one independent dispatcher per route.
// It obtains keys from the actual heap lookup, never a full scheduling snapshot.
func (t *Timer) Pass(ctx context.Context) (Report, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var report Report
	leased, err := t.config.Lease.Run(ctx, func(ctx context.Context) error {
		owner, err := t.config.Store.beginOwner()
		if err != nil {
			return err
		}
		t.owner.Store(owner)
		defer func() { t.config.Store.endOwner(owner); t.owner.Store(0) }()
		type result struct {
			tried, published int
			err              error
		}
		var results [2]result
		var wg sync.WaitGroup
		for route := uint8(1); route <= 2; route++ {
			wg.Go(func() {
				done := &results[route-1]
				if err := t.refreshRoute(ctx, route, !t.wasLeased); err != nil {
					done.err = err
					return
				}
				for ctx.Err() == nil {
					c, ok := t.config.Store.claimNext(owner, route, t.config.Clock.Now())
					if !ok {
						break
					}
					var release func()
					var err error
					if t.config.Admit != nil {
						var admission Admission
						admission, err = t.config.Admit(ctx, routeName(route), c.due.time(), c.id.key())
						if admission != nil {
							if err == nil {
								release, err = admission.Wait(ctx)
							} else {
								admission.Cancel()
							}
						}
					}
					if err == nil {
						var r storedRecord
						var ready bool
						r, ready, err = t.config.Store.prepare(ctx, c, t.config.Clock)
						if ready {
							done.tried++
							t.logTry(r)
							var published bool
							published, err = t.try(ctx, r, release)
							if published {
								done.published++
							}
						}
					}
					if release != nil {
						release()
					}
					t.config.Store.releaseClaim(c)
					done.err = errors.Join(done.err, err)
					if err != nil && !bus.IsCASConflict(err) {
						break
					}
				}
				if err := ctx.Err(); err != nil {
					done.err = errors.Join(done.err, err)
				}
			})
		}
		wg.Wait()
		for _, done := range results {
			report.Tried += done.tried
			report.Published += done.published
		}
		return errors.Join(results[0].err, results[1].err)
	})
	report.Leased = leased
	if !leased {
		err = errors.Join(err, t.refresh(ctx, false))
	}
	t.wasLeased = leased && err == nil
	return report, err
}
func (t *Timer) logTry(r storedRecord) {
	t.config.Logger.Info("intake held try", "delivery", r.deliveryLabel(), "route", string(r.Delivery.Route), "reason", r.Reason, "tries", r.Tries+1)
}

// Only publication consumes the attempt deadline. This exact pre-publication
// leader revision fences both outcomes. Never reread a successor to authorize
// an old publication's delete, and never purge its object after a failed CAS.
func (t *Timer) try(ctx context.Context, r storedRecord, release func()) (bool, error) {
	if release != nil {
		defer release()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	attempt, cancel := t.config.Clock.WithTimeout(ctx, bus.RequestTimeout)
	pubCtx := attempt
	if release != nil {
		pubCtx = context.WithValue(attempt, releaseKey{}, release)
	}
	err := t.config.Publish(pubCtx, r.Delivery)
	if err == nil {
		err = attempt.Err()
	}
	cancel()
	if release != nil {
		release()
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil && !errors.Is(err, ErrBodyAbsent) {
		return false, t.config.Store.retry(ctx, r)
	}
	absent := errors.Is(err, ErrBodyAbsent)
	if err := t.config.Store.remove(ctx, r.key, r.revision); err != nil {
		return false, err
	}
	// Drop the reference before the unchanged two-purge body deletion. A
	// failed purge leaves an unreferenced object for the reclaim to collect.
	if !absent && r.Delivery.Object != "" && t.config.DeleteObject != nil {
		if err := t.config.DeleteObject(ctx, r.Delivery.Object); err != nil {
			t.config.Logger.Warn("intake held object delete failed", "delivery", r.deliveryLabel(), "object", r.Delivery.Object, "error", err.Error())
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

type attemptJob struct {
	claim   claim
	record  storedRecord
	release func()
}

type pendingAttempt struct {
	claim     claim
	admission Admission
}

func (p *pendingAttempt) ready() bool {
	if p.admission == nil {
		return true
	}
	select {
	case <-p.admission.Ready():
		return true
	default:
		return false
	}
}

func oldestPending(pending *[ConcurrentTriesPerRoute]pendingAttempt) int {
	oldest := -1
	for i := range pending {
		c := &pending[i].claim
		if c.owner == 0 {
			continue
		}
		if oldest < 0 || c.due.before(pending[oldest].claim.due) ||
			c.due == pending[oldest].claim.due && c.id.less(pending[oldest].claim.id) {
			oldest = i
		}
	}
	return oldest
}

type tryResult struct {
	claim claim
	err   error
}

// A route registers at most eight tickets in due order. Its one dispatcher
// performs leader preparation and actual starts in that order, while eight
// independent workers map/publish and release materialization before network I/O.
func (t *Timer) runRoute(ctx context.Context, owner uint64, route uint8) error {
	if err := t.refreshRoute(ctx, route, true); err != nil {
		return err
	}
	working, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	jobs := make(chan attemptJob, ConcurrentTriesPerRoute)
	results := make(chan tryResult, ConcurrentTriesPerRoute)
	var pending [ConcurrentTriesPerRoute]pendingAttempt
	defer func() {
		cancel()
		for i := range pending {
			if pending[i].admission != nil {
				pending[i].admission.Cancel()
			}
		}
		workers.Wait()
		close(jobs)
		for job := range jobs {
			if job.release != nil {
				job.release()
			}
		}
	}()
	for range ConcurrentTriesPerRoute {
		workers.Go(func() {
			for {
				select {
				case <-working.Done():
					return
				case job := <-jobs:
					_, err := t.try(working, job.record, job.release)
					result := tryResult{claim: job.claim, err: err}
					job = attemptJob{} // Drop full data before waiting for results.
					select {
					case results <- result:
					case <-working.Done():
						return
					}
				}
			}
		})
	}
	refreshDone := make(chan error, 1)
	workers.Go(func() {
		for working.Err() == nil {
			wait := max(0, t.lastScan[route-1].Add(refreshInterval).Sub(t.config.Clock.Now()))
			if err := t.config.Clock.Sleep(working, wait); err != nil {
				return
			}
			if err := t.refreshRoute(working, route, true); err != nil {
				select {
				case refreshDone <- err:
				case <-working.Done():
				}
				return
			}
		}
	})
	active := 0
dispatch:
	for working.Err() == nil {
		for active < ConcurrentTriesPerRoute && working.Err() == nil {
			c, ok := t.config.Store.claimNext(owner, route, t.config.Clock.Now())
			if !ok {
				break
			}
			var admission Admission
			if t.config.Admit != nil {
				var err error
				admission, err = t.config.Admit(working, routeName(route), c.due.time(), c.id.key())
				if err != nil {
					if admission != nil {
						admission.Cancel()
					}
					t.config.Store.releaseClaim(c)
					return err
				}
			}
			slot := 0
			for pending[slot].claim.owner != 0 {
				slot++
			}
			pending[slot] = pendingAttempt{claim: c, admission: admission}
			active++
		}
		for oldest := oldestPending(&pending); oldest >= 0; oldest = oldestPending(&pending) {
			if !pending[oldest].ready() {
				// A newly discovered older key can arrive after younger
				// tickets were granted. Return a younger unused slot so the
				// older ticket cannot deadlock behind it. No read/start has
				// occurred for that returned claim.
				for i := range pending {
					if i != oldest && pending[i].claim.owner != 0 && pending[i].admission != nil &&
						pending[i].ready() && !pending[oldest].ready() {
						pending[i].admission.Cancel()
						t.config.Store.releaseClaim(pending[i].claim)
						pending[i] = pendingAttempt{}
						active--
						continue dispatch
					}
				}
				break
			}
			p := &pending[oldest]
			var release func()
			var err error
			if p.admission != nil {
				release, err = p.admission.Wait(working)
			}
			if err != nil {
				return err // The deferred cancellation owns every pending ticket.
			}
			r, ready, err := t.config.Store.prepare(working, p.claim, t.config.Clock)
			c := p.claim
			*p = pendingAttempt{}
			if !ready {
				if release != nil {
					release()
				}
				t.config.Store.releaseClaim(c)
				active--
				if err != nil {
					return err
				}
				continue dispatch
			}
			t.logTry(r)
			jobs <- attemptJob{claim: c, record: r, release: release}
		}
		var admissionReady <-chan struct{}
		if oldest := oldestPending(&pending); oldest >= 0 && pending[oldest].admission != nil {
			admissionReady = pending[oldest].admission.Ready()
		}
		now := t.config.Clock.Now()
		wakeAt := now.Add(refreshInterval)
		if active < ConcurrentTriesPerRoute {
			t.config.Store.mu.Lock()
			q := t.config.Store.index.heaps[route-1]
			if len(q) != 0 {
				wakeAt = t.config.Store.index.entry(q[0]).due.time()
			}
			t.config.Store.mu.Unlock()
		}
		if lateAt := t.observeLag(route, now); !lateAt.IsZero() && lateAt.Before(wakeAt) {
			wakeAt = lateAt
		}
		wake := t.config.Clock.NewTimer(max(0, wakeAt.Sub(t.config.Clock.Now())))
		select {
		case <-working.Done():
			wake.Stop()
			return nil
		case <-admissionReady:
			wake.Stop()
		case <-t.config.Store.wake[route-1]:
			wake.Stop()
		case result := <-results:
			wake.Stop()
			active--
			t.config.Store.releaseClaim(result.claim)
			if result.err != nil && !bus.IsCASConflict(result.err) {
				return result.err
			}
		case err := <-refreshDone:
			wake.Stop()
			return err
		case <-wake.C():
		}
	}
	return nil
}

func (t *Timer) runLeased(ctx context.Context) error {
	owner, err := t.config.Store.beginOwner()
	if err != nil {
		return err
	}
	t.owner.Store(owner)
	defer func() { t.config.Store.endOwner(owner); t.owner.Store(0); t.late = [2]bool{} }()
	working, cancel := context.WithCancel(ctx)
	defer cancel()
	var routes sync.WaitGroup
	results := make(chan error, 2)
	for route := uint8(1); route <= 2; route++ {
		routes.Go(func() { results <- t.runRoute(working, owner, route) })
	}
	err = <-results
	cancel()
	routes.Wait()
	return errors.Join(err, <-results)
}

// Run joins both route pools and refreshers before releasing any claims or the
// lease. No result from a previous lease can enqueue or release a later claim.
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
