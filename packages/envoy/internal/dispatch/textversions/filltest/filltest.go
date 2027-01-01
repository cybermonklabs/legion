// Package filltest runs the keyword fill to the event log's horizon, for tests and for the seed.
package filltest

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

// ToHorizon writes the rows of every event up to the event log's safe horizon once, from the
// fill's cursor, in batches with their rest, and returns: with no hold, so two fills that run at
// once take turns on the cursor row, and with no pause. It reads the horizon again while the
// horizon stands below an id an observation of it saw, 1 s and then up to 8 s apart, so every
// event committed before the call has its rows when it returns.
//
// An event whose payload the rules cannot read stops it, with the rows of the events before that
// one written and an error that names it.
//
// form selects the database schema for every document-version read. A database that predates the
// version-form migrations takes the form versions.ReadForm reads from its catalogue.
func ToHorizon(ctx context.Context, db *store.Store, horizon *events.Horizon, form versions.Form) error {
	return toHorizon(ctx, db, horizon, form, clock.Real().Sleep)
}

// ToHorizonUnpaced is ToHorizon with no rest between batches: it runs the same batches, with the
// same bounds and rules, to the same horizon, and writes the same rows, but starts each batch once
// the one before it commits rather than after waiting as long as that one ran. The rest keeps a
// fill to at most half of one backend's time on a database a server serves; this is for a database
// no server serves, where the rest protects nothing and about doubles the fill's time.
func ToHorizonUnpaced(ctx context.Context, db *store.Store, horizon *events.Horizon, form versions.Form) error {
	return toHorizon(ctx, db, horizon, form, func(context.Context, time.Duration) error { return nil })
}

func toHorizon(
	ctx context.Context,
	db *store.Store,
	horizon *events.Horizon,
	form versions.Form,
	rest func(context.Context, time.Duration) error,
) error {
	wall := clock.Real()
	fill := textversions.NewFiller(db.Pool, horizon, wall, rest, db.TextVersionsReachMargin, form)
	backoff := retry.Backoff{Base: time.Second, Cap: 8 * time.Second}
	for wait := backoff.Next(0); ; wait = backoff.Next(wait) {
		safe, err := fill.Pass(ctx)
		if err != nil {
			return err
		}
		if !fill.HeldBelow(safe) {
			return nil
		}
		if err := wall.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}
