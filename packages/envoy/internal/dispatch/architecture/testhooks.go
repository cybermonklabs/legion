//go:build testhooks

package architecture

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// RunFirstPass runs one leased pass at once, for a test that must see a pass inside its window.
func RunFirstPass(ctx context.Context, importer *Importer, leases duty.Leases, interval time.Duration) {
	if importer.HasApp() {
		syncAllLeased(ctx, importer, leases, time.Now(), cmp.Or(interval, SyncInterval))
	}
}

// RunFromStart is RunFirstPass and then Run.
func RunFromStart(ctx context.Context, importer *Importer, leases duty.Leases, interval time.Duration) {
	RunFirstPass(ctx, importer, leases, interval)
	Run(ctx, importer, leases, interval)
}

// AfterFlightTakenForTest has the importer call taken each time a sync holds a run, its own or one
// that another caller started, and waits for its answer.
func (i *Importer) AfterFlightTakenForTest(taken func()) { i.afterFlightTaken = taken }

// AfterCalledAtForTest has the importer call stamped once a sync has the time of its call and
// before it looks for a run to join.
func (i *Importer) AfterCalledAtForTest(stamped func()) { i.afterCalledAt = stamped }
