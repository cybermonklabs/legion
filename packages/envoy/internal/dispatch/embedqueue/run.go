package embedqueue

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/poolguard"
)

const gateInterval = time.Second

// maxReleaseTimeout bounds Run's release of its hold as it stops, the bound a deployment's release
// runs within; Deps.ReleaseTimeout can only shorten it (releaseBound).
const maxReleaseTimeout = 2 * time.Second

// releaseBound is how long Run's release of its hold may take: maxReleaseTimeout, or
// d.ReleaseTimeout where that is set and shorter.
func (d Deps) releaseBound() time.Duration {
	if d.ReleaseTimeout > 0 {
		return min(d.ReleaseTimeout, maxReleaseTimeout)
	}
	return maxReleaseTimeout
}

// ReserveLeases reserves the coordinator's connection and its hold renewal's connection.
func ReserveLeases(callers *store.LeaseCallers) (*pgxpool.Pool, error) {
	return callers.ForAll("embedding queue", "embedding queue hold renewal")
}

// Run starts once the process's registry admission completes, which can be before the process
// begins serving. It scans and repairs coverage under the active identity's hold, and stops both
// when the hold or fleet gate is lost or its embedder identity is no longer the active one.
func Run(ctx context.Context, deps Deps) {
	if deps.Embedder == nil {
		return
	}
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
				// The active identity can move while this process holds: its heartbeats can fail
				// and drop it out of processes.Live while its hold renews on its own connection, and
				// a live process of another identity then makes that identity active and waits for
				// the hold.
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

// Only the coordinator selects and reserves work. It releases the keys after each batch's last
// write, including when the hold is lost and the outstanding batches must stop. Each take first
// settles the rows whose text their vector row already holds (settleStored), and a take that
// settled rows and left none to embed reads again at once.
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
	for !stop || running != 0 {
		if !stop && !exhausted && running < cap(results) && !c.Now().Before(next) {
			ready, err := deps.batchReady(ctx)
			var rows []pendingRow
			var scanned, settled int
			if err == nil && ready {
				rows, err = scanPending(ctx, deps, inFlight)
				scanned = len(rows)
			}
			if err == nil {
				rows, settled, err = settleStored(ctx, deps, rows)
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
				exhausted = scanned < deps.Embedder.Limits().MaxBatchTexts
				go func() {
					_, _, blocked, throttled, err := processRows(batchCtx, deps, rows)
					results <- outcome{rows, blocked, throttled, err}
				}()
				continue
			} else if settled == 0 {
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
				exhausted = false // A throttle defers this scan, including wakes waiting for it.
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
