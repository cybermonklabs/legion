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

const settingsRetryInterval = 30 * time.Second

// SettingsCache holds one copy per process of the delivery_settings both GitHub intakes route
// by. It reads at startup and on SettingsChannel, not per message or on a polling timer.
// Valid settings changes take effect without either intake restarting. A failed read is
// retried after settingsRetryInterval unless a wake comes first. A disconnected listener
// catches up on reconnect; an older build that polls can still serve alongside it during a roll.
type SettingsCache struct {
	pool    *store.Pool
	wake    <-chan struct{}
	log     *slog.Logger
	waiting *atomic.Pointer[func(retrying bool)]
	clock   intakeClock

	current atomic.Pointer[DeliverySettings]

	read     chan struct{}
	readOnce sync.Once
}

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
// wake comes first. After each read it runs its settingsWaiting hook, when a test set one, told
// whether the read requested a retry.
func (c *SettingsCache) Run(ctx context.Context) {
	duty.RunWoken(ctx, c.loop())
}

func (c *SettingsCache) loop() duty.WokenLoop {
	return duty.WokenLoop{Wake: c.wake, Clock: c.clock, Pass: func(ctx context.Context) time.Time {
		var retryAt time.Time
		if !c.reload(ctx) {
			retryAt = c.clock.Now().Add(settingsRetryInterval)
		}
		if c.waiting != nil {
			if hook := c.waiting.Load(); hook != nil {
				(*hook)(!retryAt.IsZero())
			}
		}
		return retryAt
	}}
}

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
