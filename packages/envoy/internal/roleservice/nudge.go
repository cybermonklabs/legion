package roleservice

import (
	"context"

	"github.com/sjawhar/envoy/rolelease"
)

// nudge tells the holder of a role, its owner or the Legion daemons that this mail waits.
func (e *Engine) nudge(ctx context.Context, f rolelease.Facts, mail []rolelease.Unread) error {
	return nil
}
