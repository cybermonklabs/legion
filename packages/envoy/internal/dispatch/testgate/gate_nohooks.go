//go:build !testhooks

package testgate

import "context"

// Enter returns ctx and a leave that does nothing: the production build has no gate to wait at,
// so a pass that enters it runs at once, on its own context.
func Enter(ctx context.Context, label string) (context.Context, func()) {
	return ctx, func() {}
}
