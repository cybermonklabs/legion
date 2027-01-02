package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	gateInterval = time.Second
	holdTTL      = 15 * time.Second
)

const maxReleaseTimeout = 2 * time.Second

func (d Deps) releaseBound() time.Duration {
	if d.ReleaseTimeout > 0 {
		return min(d.ReleaseTimeout, maxReleaseTimeout)
	}
	return maxReleaseTimeout
}

// LeaseCallers returns the names that boot reserves for the embedding queue: its hold's statements
// and the hold's renewal.
func LeaseCallers() []string { return []string{"embedding queue", "embedding queue hold renewal"} }

// Run works off the due items of embedding_queue while it holds the queue.
func Run(ctx context.Context, deps Deps) {
	if deps.Embedder == nil {
		return
	}
	for ctx.Err() == nil {
		ask, asked := deps.clock().WithTimeout(ctx, holdTTL)
		err := deps.checkActive(ask, deps.Leases)
		asked()
		if err == nil {
			deps.Holder = uuid.New()
			var hold *duty.Hold
			hold, err = duty.TryHold(ctx, deps.Leases, HoldName, deps.Holder, duty.HoldOptions{
				TTL: holdTTL, Renew: 5 * time.Second, Margin: 2 * time.Second,
			})
			if hold != nil {
				slog.Info("dispatch embedqueue: took the hold", "holder", deps.Holder)
				err = runHeld(ctx, deps, hold)
				slog.Info("dispatch embedqueue: stopped holding the queue", "holder", deps.Holder, "reason", err)
				releasing, cancel := context.WithTimeout(context.WithoutCancel(ctx), deps.releaseBound())
				if releaseErr := hold.Release(releasing); releaseErr != nil {
					slog.Warn("dispatch embedqueue: release the hold", "error", releaseErr)
				}
				cancel()
			}
		}
		if err != nil && ctx.Err() == nil && !errors.Is(err, duty.ErrHoldLost) && !inactive(err) {
			slog.Warn("dispatch embedqueue: hold or gate check failed", "error", err)
		}
		if deps.clock().Sleep(ctx, gateInterval) != nil {
			return
		}
	}
}

func (d Deps) checkActive(ctx context.Context, db upkeep.Leases) error {
	gate, err := upkeep.ReadGate(ctx, db)
	if err != nil {
		return err
	}
	if !gate.On {
		return errQueueGateOff
	}
	own := d.Embedder.Identity()
	active, err := activeIdentity(ctx, db, own)
	if err != nil {
		return err
	}
	if active != own {
		return errIdentityInactive
	}
	return nil
}

func (d Deps) forHold() Deps {
	d.proven, d.unrecorded = newProof(), newUnrecordedFailures()
	if d.enqueued == nil {
		d.enqueued = make(chan struct{}, 1)
	}
	return d
}

func inactive(err error) bool {
	return errors.Is(err, errQueueGateOff) || errors.Is(err, errIdentityInactive)
}

func (d Deps) watchActive(ctx context.Context) error {
	ticker := time.NewTicker(gateInterval)
	defer ticker.Stop()
	for passed := d.clock().Now(); ; {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		read, done := d.clock().WithDeadline(ctx, passed.Add(holdTTL))
		err := d.askMayRun(read, d.Leases)
		done()
		switch {
		case err == nil:
			passed = d.clock().Now()
		case inactive(err) || errors.Is(err, duty.ErrHoldLost) || ctx.Err() != nil:
			return err
		case d.clock().Now().Sub(passed) >= holdTTL:
			return fmt.Errorf("no gate check under the hold passed for %s: %w", holdTTL, err)
		default:
			slog.Warn("dispatch embedqueue: gate check under the hold failed; it runs again", "error", err, "retryIn", gateInterval)
		}
	}
}

func runHeld(parent context.Context, deps Deps, hold *duty.Hold) error {
	ctx, cancel := context.WithCancelCause(parent)
	deps = deps.forHold()
	var wg sync.WaitGroup
	defer func() {
		cancel(nil)
		wg.Wait()
	}()
	coverageCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return err
	}
	scanCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return err
	}
	wg.Go(func() {
		select {
		case <-ctx.Done():
		case <-hold.Lost():
			cancel(duty.ErrHoldLost)
		}
	})
	wg.Go(func() { cancel(deps.watchActive(ctx)) })
	wg.Go(func() { runCoverage(coverageCtx, deps) })
	if deps.Wake != nil {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case _, ok := <-deps.Wake:
					if !ok {
						return
					}
					deps.signalEnqueued()
				}
			}
		})
	}
	duty.RunWoken(scanCtx, duty.WokenLoop{
		Wake: deps.enqueued, MinGap: retryInterval, Clock: deps.clock(),
		Hooks: deps.wokenHooks(),
		Pass:  func(ctx context.Context) time.Time { return scanPass(ctx, deps) },
	})
	return context.Cause(ctx)
}

const nextPendingDue = `select min(next_attempt_at) from embedding_queue where not dead`

func scanPass(ctx context.Context, deps Deps) time.Time {
	err := scan(ctx, deps)
	floor := deps.clock().Now().Add(retryInterval)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch embedqueue: scan", "error", err)
		}
		return floor
	}
	var due *time.Time
	if err := deps.Store.Pool.QueryRow(ctx, nextPendingDue).Scan(&due); err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch embedqueue: read the next pending embedding's due time", "error", err)
		}
		return floor
	}
	if due == nil {
		return time.Time{}
	}
	if due.Before(floor) {
		return floor
	}
	return *due
}

func scan(ctx context.Context, deps Deps) error {
	type outcome struct {
		rows               []pendingRow
		failed             int
		blocked, throttled bool
		err                error
	}
	results := make(chan outcome, 2)
	deps.writing = new(sync.Mutex)
	inFlight := make(map[pendingKey]struct{})
	unstored := make(map[pendingKey]time.Time)
	running, consecutiveThrottles := 0, 0
	var next time.Time
	var stop, exhausted, forOthers bool
	var firstErr error
	c := deps.clock()
	throttledBackoff := batchBackoff(rand.Int64N)
	limit := deps.Embedder.Limits().MaxBatchTexts
	after := scanStart
	for !stop || running != 0 {
		if !stop && !exhausted && running < cap(results) && !c.Now().Before(next) {
			for key, until := range unstored {
				if !c.Now().Before(until) {
					delete(unstored, key)
					delete(inFlight, key)
				}
			}
			var batch dueBatch
			var err error
			if forOthers {
				batch, err = nextForOthers(ctx, deps, slices.Collect(maps.Keys(inFlight)))
			}
			inOrder := err == nil && len(batch.rows) == 0 && batch.settled == 0
			if inOrder {
				batch, err = nextBatch(ctx, deps, inFlight, after)
				if batch.scanned == limit {
					after = batch.last
				}
			}
			forOthers = !forOthers
			if rows := batch.rows; err != nil {
				firstErr, stop = err, true
			} else if len(rows) != 0 {
				batchCtx, err := poolguard.ForConcurrentRead(ctx)
				if err != nil {
					firstErr, stop = err, true
					continue
				}
				for _, row := range rows {
					inFlight[row.key()] = struct{}{}
				}
				running++
				next = c.Now().Add(batchPause)
				exhausted = inOrder && batch.scanned < limit
				go func() {
					_, failed, blocked, throttled, err := processRows(batchCtx, deps, rows)
					results <- outcome{rows, failed, blocked, throttled, err}
				}()
				continue
			} else if batch.settled == 0 && batch.scanned < limit {
				exhausted = true
			}
		}
		if running == 0 && (stop || exhausted) {
			break
		}
		var timer clock.Timer
		var due <-chan time.Time
		if !stop && !exhausted && running < cap(results) {
			timer = c.NewTimer(max(0, next.Sub(c.Now())))
			due = timer.C()
		}
		done := ctx.Done()
		if stop {
			done = nil
		}
		select {
		case <-done:
			stop = true
		case <-due:
		case result := <-results:
			running--
			for _, row := range result.rows {
				if result.failed == 0 {
					delete(inFlight, row.key())
				} else {
					unstored[row.key()] = c.Now().Add(retryInterval)
				}
			}
			if result.err != nil || result.blocked {
				if firstErr == nil {
					firstErr = result.err
				}
				stop = true
			} else if result.throttled {
				exhausted = false
				consecutiveThrottles++
				backoff := c.Now().Add(retryInterval + throttledBackoff.Wait(consecutiveThrottles))
				if backoff.After(next) {
					next = backoff
				}
			} else {
				consecutiveThrottles = 0
			}
		}
		if timer != nil {
			timer.Stop()
		}
	}
	return firstErr
}
