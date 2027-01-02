package health

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
)

type kvCache interface {
	Rewatch(context.Context, *nats.Conn) error
	WatchErr() error
	NeedsRead() bool
	Disconnected()
	Ping() error
	ReadErr() error
	StopWatch()
	EndWatch(context.Context)
}

// Cache is a store's copy of a bucket, which a watcher keeps.
type Cache struct {
	name    string
	cache   kvCache
	buckets []string
	missing *MissingBuckets
}

// StopWatch retires the watcher for a stop. Its consumer on the server ends as the client drains.
func (c Cache) StopWatch() { c.cache.StopWatch() }

func (c Cache) bucketMissing() bool { return c.missing.holdsAnyOf(c.buckets) }

func (c Cache) readsAnyOf(buckets []string) bool { return anyOf(c.buckets, buckets) }

// Caches returns the caches of the listener, none where ciStore is nil.
func Caches(ciStore *cistore.Store, missing *MissingBuckets) []Cache {
	if ciStore == nil {
		return nil
	}
	return []Cache{{name: "CI", cache: ciStore, buckets: []string{bus.CIStateBucket}, missing: missing}}
}

func rewatchListenerKVWatchers(ctx context.Context, conn *nats.Conn, caches []Cache) error {
	var errs []error
	for _, c := range caches {
		if c.bucketMissing() {
			continue
		}
		if err := c.cache.Rewatch(ctx, conn); err != nil {
			errs = append(errs, fmt.Errorf("rewatch %s cache: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}

func endListenerKVWatchers(ctx context.Context, caches []Cache) {
	var ended sync.WaitGroup
	for _, c := range caches {
		ended.Go(func() { c.cache.EndWatch(ctx) })
	}
	ended.Wait()
}

// FollowConnection moves the watcher of each cache to each new connection of client, and ends it before
// the client drains.
func FollowConnection(client *bus.Client, caches []Cache) {
	client.AddDisconnectHook(func() {
		for _, c := range caches {
			c.cache.Disconnected()
		}
	})
	client.AddReconnectHook(func(ctx context.Context, conn *nats.Conn) error {
		return rewatchListenerKVWatchers(ctx, conn, caches)
	})
	client.AddDrainHook(func(ctx context.Context) {
		endListenerKVWatchers(ctx, caches)
	})
}

func rebuildCannotRepair(err error) bool {
	var missing *bucketsMissingError
	return errors.As(err, &missing)
}

func isUnrecoverableSelfHealthFailure(err error, client *bus.Client, caches []Cache) bool {
	if err == nil || rebuildCannotRepair(err) || !client.Connected() {
		return false
	}
	if errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrStreamNotFound) {
		return true
	}
	for _, c := range caches {
		if !c.bucketMissing() && (c.cache.WatchErr() != nil || c.cache.NeedsRead()) {
			return true
		}
	}
	return false
}

// StartMonitor probes the buckets and the caches every interval until ctx ends, and rebuilds the watchers
// where a fault calls for it. After three such faults in a row it sends this process a SIGTERM. The
// channel closes when the monitor has ended.
func StartMonitor(ctx context.Context, logger *logging.Logger, client *bus.Client, copied []string, missing *MissingBuckets, caches []Cache, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(ctx, clock.Real(), logger,
			func() error { return probeSelfHealth(ctx, logger, client.JS(), copied, missing, caches) },
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, caches) },
			client.Connected,
			func() error {
				if !client.Connected() {
					return nats.ErrConnectionClosed
				}
				return rewatchListenerKVWatchers(ctx, client.Connection(), caches)
			},
			func() { _ = syscall.Kill(os.Getpid(), syscall.SIGTERM) },
			interval, 3)
	}()
	return done
}

func runSelfHealthMonitor(
	ctx context.Context,
	clk clock.Clock,
	logger *logging.Logger,
	probe func() error,
	isUnrecoverable func(error) bool,
	connected func() bool,
	rebuild func() error,
	terminate func(),
	interval time.Duration,
	threshold int,
) {
	ticks := clock.NewTicker(clk, interval, false)
	logger.Info("self-health monitor started")
	defer ticks.Stop()
	failures := 0
	terminalFailures := 0
	readsDisconnected := func() bool { return connected != nil && !connected() }
	for ; ; ticks.Next() {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
		}
		if ctx.Err() != nil {
			return
		}
		ticks.Took()
		err := probe()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			logger.Warn("self-health probe failed", slog.Int("consecutive", failures), slog.Int("threshold", threshold), slog.String("error", err.Error()))
			if readsDisconnected() || isUnrecoverable == nil || !isUnrecoverable(err) {
				terminalFailures = 0
				continue
			}
			terminalFailures++
			if rebuild != nil {
				rebuildErr := rebuild()
				if ctx.Err() != nil {
					return
				}
				if rebuildErr != nil {
					logger.Error("self-health rebuild failed", slog.Int("consecutive", terminalFailures), slog.String("error", rebuildErr.Error()))
				} else {
					logger.Info("self-health rebuild started", slog.Int("consecutive", terminalFailures))
					err = probe()
					if ctx.Err() != nil {
						return
					}
					if err != nil {
						logger.Warn("self-health probe after rebuild failed", slog.Int("consecutive", terminalFailures), slog.String("error", err.Error()))
						if readsDisconnected() || rebuildCannotRepair(err) {
							terminalFailures = 0
						}
					}
				}
			}
		}
		if err == nil {
			if failures > 0 {
				logger.Info("self-health recovered", slog.Int("prior_consecutive_failures", failures))
			}
			failures = 0
			terminalFailures = 0
			continue
		}
		if terminalFailures < threshold {
			continue
		}
		logger.Error("self-health terminal failure threshold exceeded; terminating for restart",
			slog.String("error", err.Error()),
		)
		if terminate != nil {
			terminate()
		}
		return
	}
}

var errCacheNeedsRead = errors.New("the cache does not follow its bucket and no read of it is under way")

func checkSelfHealth(caches []Cache, reread func()) error {
	for _, c := range caches {
		if c.bucketMissing() {
			continue
		}
		if err := c.cache.Ping(); err != nil {
			if errors.Is(err, nats.ErrStreamNotFound) {
				reread()
				if c.bucketMissing() {
					continue
				}
			}
			return fmt.Errorf("%s kv: %w", c.name, err)
		}
		if c.cache.NeedsRead() {
			return fmt.Errorf("%s kv: %w", c.name, errCacheNeedsRead)
		}
	}
	return nil
}

func probeSelfHealth(ctx context.Context, logger *logging.Logger, js nats.JetStreamContext, copied []string, missing *MissingBuckets, caches []Cache) error {
	reread := func() { checkCopiedBuckets(ctx, logger, js, copied, missing) }
	reread()
	if err := checkSelfHealth(caches, reread); err != nil {
		return err
	}
	return missing.err()
}
