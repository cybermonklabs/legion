package delivery

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SettingsChannel is the Postgres notification channel a delivery_settings change announces itself
// on at commit (delivery_settings_changed, migration 0156): any change but the freshness columns
// every GitHub event and reconcile pass rewrite. It is the channel whose pglisten.Hub wake the
// server passes to StartIntakes.
const SettingsChannel = "dispatch_delivery_settings"

// settingsRetryInterval is how soon a SettingsCache reads delivery_settings again after a read
// that failed, from that read's end, on the cache's clock (SettingsCache.clock). Only a failure
// arms it: a cache whose last read succeeded reads again on its wake alone. It is the period the
// intake polled the row at before the cache, so no path reads it more often than that did.
const settingsRetryInterval = 30 * time.Second

// SettingsCache holds the delivery settings both intakes route by, read from delivery_settings at
// start and again each time its wake is signalled, rather than on a timer or per message. In the
// server the wake is the shared listener's (pglisten.Hub) on SettingsChannel, which the hub also
// signals after every LISTEN it makes: a change made while the listener had no connection is read
// once it has one again. A cache with no wake reads the row once.
//
// While the listener is down, a change waits for its reconnect; the release before this one, which
// still polls every 30 s, may run beside it during a roll and read the change sooner.
type SettingsCache struct {
	pool *store.Pool
	wake <-chan struct{}
	// log is where the cache writes a read that failed and a malformed deploy repository: the
	// intakes' logger (intakeTuning.log), given at construction.
	log *slog.Logger
	// waiting is the intakes' settingsWaiting hook (intakeTuning.settingsWaiting), given at
	// construction with the logger, which Run runs as it blocks in its wait; nil for a cache built
	// with no tuning.
	waiting *atomic.Pointer[func(retrying bool)]
	// clock is the time Run's retry of a read that failed runs on (settingsRetryInterval): the
	// intakes' clock (intakeTuning.clock), given at construction with the logger, which is
	// clock.Real in production and may be a test's clocktest.Fake; clock.Real for a cache built with
	// no tuning.
	clock intakeClock

	current atomic.Pointer[DeliverySettings]

	// read is closed by the first read that answered (reload), and readOnce closes it once.
	read     chan struct{}
	readOnce sync.Once
}

// newSettingsCache builds a cache over pool's delivery_settings that reads again on each signal on
// wake, logs to tuning's logger, arms its retry on tuning's clock and runs tuning's settingsWaiting
// hook as it waits (startIntakes passes the intakes' tuning, intakeTuning.log, intakeTuning.clock
// and intakeTuning.settingsWaiting); a nil tuning logs to the default logger as it is now, retries
// on the real clock and runs no hook. It holds nothing until Run (or reload) has read the row.
func newSettingsCache(pool *store.Pool, wake <-chan struct{}, tuning *intakeTuning) *SettingsCache {
	cache := &SettingsCache{pool: pool, wake: wake, log: slog.Default(), clock: clock.Real(), read: make(chan struct{})}
	if tuning != nil {
		cache.log, cache.waiting, cache.clock = cmp.Or(tuning.log, cache.log), &tuning.settingsWaiting, tuning.clock
	}
	return cache
}

// Read returns a channel closed once the cache's first read of delivery_settings has answered,
// whatever it found: settings, no row, or a deploy repository it refused. A read that failed is no
// answer, and Run makes it again. The delivery intake binds its durable only after it (Intake.Run),
// so a deployment with settings never routes an envelope by the nil the cache holds before then.
func (c *SettingsCache) Read() <-chan struct{} {
	return c.read
}

// Load returns the latest settings the cache read whose deploy repository is a well-formed
// owner/repo (refs.SplitGitHubRepo), or nil while it has read none. A later read that finds no
// row, or a malformed repository, leaves the settings before it in place.
func (c *SettingsCache) Load() *DeliverySettings {
	return c.current.Load()
}

// Run reads delivery_settings at once, then each time the wake is signalled, until ctx ends. A read
// that fails is made again settingsRetryInterval after it ended, on the cache's clock, unless a
// wake comes first. Each time it blocks in that wait it runs its settingsWaiting hook first, when
// a test set one, told whether the retry is armed.
func (c *SettingsCache) Run(ctx context.Context) {
	duty.RunWoken(ctx, c.loop())
}

// loop is the woken loop Run runs, with no lease and no least gap between reads: its boot pass
// reads at once, a wake that comes while a read runs earns a read after it, and so does one
// already waiting at the start, after the boot read. A read that answered asks for nothing more,
// so the loop then holds no timer and waits for its wake alone; one that failed asks to read again
// settingsRetryInterval after it ended, on c.clock, and a wake during that wait reads at once.
func (c *SettingsCache) loop() duty.WokenLoop {
	var retryAt time.Time
	loop := duty.WokenLoop{Wake: c.wake, Clock: c.clock, Pass: func(ctx context.Context) time.Time {
		retryAt = time.Time{}
		if !c.reload(ctx) {
			retryAt = c.clock.Now().Add(settingsRetryInterval)
		}
		return retryAt
	}}
	if c.waiting != nil {
		loop.Waiting = func(at time.Time, timed bool) {
			// The helper also reports its immediately due boot and wake passes. The
			// intakes' hook reports only a failed read's retry or a rest after a read.
			if timed && (retryAt.IsZero() || !at.Equal(retryAt)) {
				return
			}
			if hook := c.waiting.Load(); hook != nil {
				(*hook)(timed)
			}
		}
	}
	return loop
}

// reload reads delivery_settings and stores what it read when its deploy repository is well
// formed. It reports false only for a read that failed, which Run makes again: no row, or a
// malformed repository, is an answer, and the write that fixes it notifies.
func (c *SettingsCache) reload(ctx context.Context) bool {
	settings, err := GetSettings(ctx, c.pool)
	switch {
	case errors.Is(err, ErrNoSettings):
		c.readOnce.Do(func() { close(c.read) })
		return true
	case err != nil:
		if ctx.Err() == nil {
			c.log.Error("dispatch delivery: read settings for the intakes", "error", err)
		}
		return false
	}
	defer c.readOnce.Do(func() { close(c.read) })
	if _, _, err := refs.SplitGitHubRepo(settings.DeployRepo); err != nil {
		c.log.Error("dispatch delivery: deploy_repo setting", "error", err)
		return true
	}
	c.current.Store(&settings)
	return true
}
