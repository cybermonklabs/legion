//go:build testhooks

package architecture

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// RunFromStart is Run with one leased pass as it starts.
func RunFromStart(ctx context.Context, importer *Importer, leases duty.Leases, interval time.Duration) {
	interval = cmp.Or(interval, SyncInterval)
	if importer.HasApp() {
		syncAllLeased(ctx, importer, leases, time.Now(), interval)
	}
	Run(ctx, importer, leases, interval)
}
