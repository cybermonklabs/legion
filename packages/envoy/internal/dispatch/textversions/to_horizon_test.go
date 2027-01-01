package textversions

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/filltest/passloop"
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

func (f *filler) toHorizon(ctx context.Context) error {
	return passloop.ToHorizon(ctx, f, f.clock)
}
