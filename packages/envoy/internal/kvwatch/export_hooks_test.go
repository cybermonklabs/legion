//go:build testhooks

package kvwatch

import "context"

func TakeWithinAfter[T any](ctx context.Context, c <-chan T, ended func()) (T, bool) {
	return takeWithin(context.WithValue(ctx, lastTakeKey{}, ended), c)
}
