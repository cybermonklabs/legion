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
// Context's is, and the function that releases it. The product's bound ends nothing, as no wait
// here for a fact takes a bound from its caller but the two legacy.go keeps for the callers not
// yet moved off them (WithinPolling, Holds): a call the remote never answers fails its test where
// the test's waits do. Under -timeout 0 the call has no end but its own context's.
//
// It exists beside clock.Deadline, the end a test hands a product's bound elsewhere, because a
// Deadline arms its span on the product's clock, counted from that clock's Now: on the fake clocks
// the code flow, the listener's auth check and cistore's stampsOn read the time from, that span is
// not what is left to the test's give-up, and on a fake that keeps the timers too it ends only
// when the fake is moved. The arm ends the call on the wall clock, whatever clock the product
// keeps.
func BoundArm(t testing.TB) func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		end, bounded := GiveUpAt(t)
		if !bounded {
			return context.WithCancel(ctx)
		}
		return context.WithDeadline(ctx, end)
	}
}
