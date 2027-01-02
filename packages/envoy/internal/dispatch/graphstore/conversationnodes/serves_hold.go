package conversationnodes

import "context"

type servesAboveOpen struct{}

// OpenServesAbove is ctx with the writes open that make a check serve a requirement of an issue
// above the check's own, on every issue. Only a test server opens them so
// (core.TestHooks.OpensServesAbove): a server of this release makes no such link, so no server of
// an earlier release, which reads such a link as one of the check's own issue, meets one.
func OpenServesAbove(ctx context.Context) context.Context {
	return context.WithValue(ctx, servesAboveOpen{}, true)
}

// ServesAboveOpen reports whether a write may make a check serve a requirement of an issue above
// the check's own. No write may yet, unless ctx opens such writes (OpenServesAbove). A link that
// the store already holds stays, and a write that keeps it is no such write.
func ServesAboveOpen(ctx context.Context) bool {
	open, _ := ctx.Value(servesAboveOpen{}).(bool)
	return open
}
