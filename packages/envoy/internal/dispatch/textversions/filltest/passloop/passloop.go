// Package passloop runs the passes of a keyword fill up to the event log's horizon. It does not
// import the fill, so that the fill's own tests run the loop that package filltest runs.
package passloop

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
)

// Filler is a keyword fill, as textversions.NewFiller makes it.
type Filler interface {
	Pass(ctx context.Context) (safe int64, err error)
	HeldBelow(safe int64) bool
}

// ToHorizon runs passes until one leaves no id an observation saw above the horizon it read: a
// pass that ends with the horizon held below such an id (Horizon.Gap), or with the horizon proven
// past the safe it read by another reader of it, is followed by another 1 s later on c, doubling to
// 8 s. The horizon waits on every event write of this database, and one that rolls back ends with
// no notification, so nothing else says when to read it again.
func ToHorizon(ctx context.Context, fill Filler, c clock.Clock) error {
	backoff := retry.Backoff{Base: time.Second, Cap: 8 * time.Second}
	for wait := backoff.Next(0); ; wait = backoff.Next(wait) {
		safe, err := fill.Pass(ctx)
		if err != nil {
			return err
		}
		if !fill.HeldBelow(safe) {
			return nil
		}
		if err := c.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}
