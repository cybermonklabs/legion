package testwait

import (
	"context"
	"testing"
	"time"
)

// BoundArm uses the test's wall-clock give-up so a slow real IO response is not mistaken
// for a product timeout. clock.Deadline instead arms its span on the product's clock:
// a fake can hold that timer or advance it before the remote has answered.
func BoundArm(t testing.TB) func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		end, bounded := GiveUpAt(t)
		if !bounded {
			return context.WithCancel(ctx)
		}
		return context.WithDeadline(ctx, end)
	}
}
