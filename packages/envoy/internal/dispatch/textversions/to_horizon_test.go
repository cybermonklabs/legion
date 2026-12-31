package textversions

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

var (
	ruleTypes = currentRules.types
	askTypes  = currentRules.askTypes
)

func FillToHorizon(ctx context.Context, db *store.Store, horizon *events.Horizon, form versions.Form) error {
	wall := clock.Real()
	return NewFiller(db.Pool, horizon, wall, wall.Sleep, db.TextVersionsReachMargin, form).toHorizon(ctx)
}

// toHorizon runs passes until one leaves no id an observation saw above the horizon it read: a
// pass that ends with the horizon held below such an id (Horizon.Gap), or with the horizon proven
// past the safe it read by another reader of it, is followed by another 1 s later on the fill's
// clock, doubling to 8 s. The horizon waits on every event write of this database, and one that
// rolls back ends with no notification, so nothing else says when to read it again.
func (f *filler) toHorizon(ctx context.Context) error {
	wait := rereadBackoff.Next(0)
	for {
		safe, err := f.Pass(ctx)
		if err != nil {
			return err
		}
		if !f.HeldBelow(safe) {
			return nil
		}
		if err := f.clock.Sleep(ctx, wait); err != nil {
			return err
		}
		wait = rereadBackoff.Next(wait)
	}
}
