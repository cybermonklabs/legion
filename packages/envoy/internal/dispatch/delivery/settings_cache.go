package delivery

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const SettingsChannel = "dispatch_delivery_settings"

const settingsRetryInterval = 30 * time.Second

type SettingsCache struct {
	pool  *store.Pool
	wake  <-chan struct{}
	log   *slog.Logger
	hooks *intakeHooks
	clock intakeClock

	current atomic.Pointer[DeliverySettings]

	read     chan struct{}
	readOnce sync.Once
}

func newSettingsCache(pool *store.Pool, wake <-chan struct{}, tuning *intakeTuning) *SettingsCache {
	cache := &SettingsCache{pool: pool, wake: wake, log: slog.Default(), hooks: &intakeHooks{}, clock: clock.Real(), read: make(chan struct{})}
	if tuning != nil {
		cache.log, cache.hooks, cache.clock = cmp.Or(tuning.log, cache.log), &tuning.intakeHooks, tuning.clock
	}
	return cache
}

func (c *SettingsCache) Read() <-chan struct{} {
	return c.read
}

func (c *SettingsCache) Load() *DeliverySettings {
	return c.current.Load()
}

func (c *SettingsCache) Run(ctx context.Context) {
	duty.RunWoken(ctx, c.loop())
}

func (c *SettingsCache) loop() duty.WokenLoop {
	return duty.WokenLoop{Wake: c.wake, Clock: c.clock, Pass: func(ctx context.Context) time.Time {
		var retryAt time.Time
		if !c.reload(ctx) {
			retryAt = c.clock.Now().Add(settingsRetryInterval)
		}
		c.hooks.runAfterSettingsPass(!retryAt.IsZero())
		return retryAt
	}}
}

func (c *SettingsCache) reload(ctx context.Context) bool {
	settings, err := GetSettings(ctx, c.pool)
	switch {
	case errors.Is(err, ErrNoSettings):
		// No row (never saved, deleted, or a test restore to a snapshot without one): hold none,
		// not the settings read before.
		c.current.Store(nil)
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
