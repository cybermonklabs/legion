package embedqueue

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/poolguard"
)

const gateInterval = time.Second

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

func Run(ctx context.Context, deps Deps) {
	if deps.Embedder == nil {
		return
	}
	deps.traceDrain = os.Getenv("DISPATCH_PROBE_EMBED_DRAIN") == "1"
	for ctx.Err() == nil {
		gate, err := upkeep.ReadGate(ctx, deps.Leases)
		if err == nil && gate.On {
			var identity string
			own := deps.Embedder.Identity()
			identity, err = activeIdentity(ctx, deps.Leases, own)
			if err == nil && identity == own {
				deps.Holder = uuid.New()
				var hold *duty.Hold
				hold, err = duty.TryHold(ctx, deps.Leases, HoldName, deps.Holder, duty.HoldOptions{
					TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second,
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
		}
		if err != nil && ctx.Err() == nil && !errors.Is(err, duty.ErrHoldLost) && !errors.Is(err, errQueueGateOff) &&
			!errors.Is(err, errIdentityInactive) {
			slog.Warn("dispatch embedqueue: hold or gate check failed", "error", err)
		}
		if deps.clock().Sleep(ctx, gateInterval) != nil {
			return
		}
	}
}

func runHeld(parent context.Context, deps Deps, hold *duty.Hold) error {
	ctx, cancel := context.WithCancelCause(parent)
	deps.proven = newProof()
	if deps.enqueued == nil {
		deps.enqueued = make(chan struct{}, 1)
	}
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
		ticker := time.NewTicker(gateInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-hold.Lost():
				cancel(duty.ErrHoldLost)
				return
			case <-ticker.C:
				gate, err := upkeep.ReadGate(ctx, deps.Leases)
				if err != nil {
					cancel(err)
					return
				}
				if !gate.On {
					cancel(errQueueGateOff)
					return
				}
				own := deps.Embedder.Identity()
				active, err := activeIdentity(ctx, deps.Leases, own)
				if err != nil {
					cancel(err)
					return
				}
				if active != own {
					cancel(errIdentityInactive)
					return
				}
			}
		}
	})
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
		Waiting: deps.scanWaiting, Idle: deps.idle,
		Pass: func(ctx context.Context) time.Time { return scanPass(ctx, deps) },
	})
	return context.Cause(ctx)
}

const nextPendingDue = `select min(next_attempt_at) from embedding_queue where not dead`

func scanPass(ctx context.Context, deps Deps) (next time.Time) {
	if deps.traceDrain {
		start := time.Now()
		defer func() {
			slog.Info("dispatch embedqueue: probe scan", "holder", deps.Holder, "started", start,
				"elapsed", time.Since(start), "next", next)
		}()
	}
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
		blocked, throttled bool
		err                error
	}
	results := make(chan outcome, 2)
	inFlight := make(map[pendingKey]struct{})
	running, consecutiveThrottles := 0, 0
	var next time.Time
	var stop, exhausted bool
	var firstErr error
	c := deps.clock()
	throttledBackoff := batchBackoff(rand.Int64N)
	limit := deps.Embedder.Limits().MaxBatchTexts
	after := scanStart
	for !stop || running != 0 {
		if !stop && !exhausted && running < cap(results) && !c.Now().Before(next) {
			pickStarted := time.Now()
			ready, err := deps.batchReady(ctx)
			pickReady := time.Now()
			var rows []pendingRow
			var scanned, settled int
			if err == nil && ready {
				var last scanCursor
				rows, last, err = scanPending(ctx, deps, inFlight, after)
				scanned = len(rows)
				if scanned == limit {
					after = last
				}
			}
			pickScanned := time.Now()
			if err == nil {
				rows, err = withoutHeldOwners(ctx, deps, rows)
			}
			if err == nil {
				rows, settled, err = settleStored(ctx, deps, rows)
			}
			if deps.traceDrain {
				slog.Info("dispatch embedqueue: probe selection", "holder", deps.Holder, "started", pickStarted,
					"ready", ready, "ready_time", pickReady.Sub(pickStarted), "read_time", pickScanned.Sub(pickReady),
					"owner_and_settle_time", time.Since(pickScanned), "scanned", scanned, "selected", len(rows),
					"settled", settled, "error", err != nil)
			}
			if err != nil {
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
				exhausted = scanned < limit
				go func() {
					_, _, blocked, throttled, err := processRows(batchCtx, deps, rows)
					results <- outcome{rows, blocked, throttled, err}
				}()
				continue
			} else if settled == 0 && scanned < limit {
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
				delete(inFlight, row.key())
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
