package delivery

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const (
	waitingAgeEvery = 10 * time.Second
	waitingAgeBound = 5 * time.Second
	waitingAgeName  = "envoy_dispatch_delivery_changes_waiting_oldest_seconds"
)

const oldestWaitingSQL = `
	select coalesce(floor(extract(epoch from clock_timestamp() - (
		select at from delivery_changes_pending order by id limit 1
	))), 0)::bigint`

// RunWaitingAge gives registry the age of the oldest change that waits for its move into the change
// log, 0 when none waits, and reads it every ten seconds until ctx ends. The metric is absent before
// the first read and after a read that failed.
func RunWaitingAge(ctx context.Context, pool *store.Pool, registry *metrics.Registry, c clock.Clock) {
	const unread = -1
	var age atomic.Int64
	age.Store(unread)
	registry.NewOptionalGaugeFunc(waitingAgeName,
		"Seconds the oldest delivery change has waited for its move into the change log, 0 when none waits",
		func() (int64, bool) {
			seconds := age.Load()
			return seconds, seconds != unread
		})
	ctx = poolguard.WithTransactionTracking(ctx)
	read := func() (seconds int64, err error) {
		bounded, cancel := c.WithTimeout(ctx, waitingAgeBound)
		defer cancel()
		err = pool.QueryRow(bounded, oldestWaitingSQL).Scan(&seconds)
		return seconds, err
	}
	for {
		seconds, err := read()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			seconds = unread
			slog.Warn("dispatch: could not read how long the oldest delivery change has waited; trying again", "error", err)
		}
		age.Store(seconds)
		if c.Sleep(ctx, waitingAgeEvery) != nil {
			return
		}
	}
}
