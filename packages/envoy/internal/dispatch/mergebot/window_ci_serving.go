package mergebot

import "context"

type windowCIServingKey struct{}

func withWindowCIServing(ctx context.Context, event bool) context.Context {
	return context.WithValue(ctx, windowCIServingKey{}, event)
}

// WindowCIServingOf is whether the merge bot's read of a pull request that ctx carries read its head
// in the event serving mode, and ok false where ctx carries no such read.
func WindowCIServingOf(ctx context.Context) (event, ok bool) {
	event, ok = ctx.Value(windowCIServingKey{}).(bool)
	return event, ok
}
