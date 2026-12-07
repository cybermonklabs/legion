package testwait

import (
	"context"
	"testing"
	"time"
)

// BoundArm is the arm a product hands each call it would bound itself, when a test gives it one in
// place of that bound (oidc.WithWaitArm): a product's fixed bound on a call is for a remote that
// accepts the call and never answers, while a test's own remote answers in the machine's time,
// which on a loaded machine can be longer, and a test of what the answer does would read the
// bound's timeout as the answer. Given the call's context and the product's bound, the arm returns
// that context ended where every wait here gives up (GiveUpAt), read as the call begins, as
// Context's is, and the function that releases it. The product's bound ends nothing, since no wait
// here takes a bound from its caller: a call the remote never answers fails its test where the
// test's waits do. Under -timeout 0 the call has no end but its own context's.
func BoundArm(t testing.TB) func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		end, bounded := GiveUpAt(t)
		if !bounded {
			return context.WithCancel(ctx)
		}
		return context.WithDeadline(ctx, end)
	}
}
