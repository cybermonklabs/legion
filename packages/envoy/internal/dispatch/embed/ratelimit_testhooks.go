//go:build testhooks

package embed

import (
	"context"

	"golang.org/x/time/rate"
)

// ResetForTest restores the limiter's pacing interval to rateLimitFloor and replaces its token
// bucket under its own lock so the next call after a test reset starts at the floor rate.
func (r *RateLimitedEmbedder) ResetForTest(_ context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.interval = rateLimitFloor
	r.limiter = rate.NewLimiter(rate.Every(rateLimitFloor), 1)
	return nil
}
