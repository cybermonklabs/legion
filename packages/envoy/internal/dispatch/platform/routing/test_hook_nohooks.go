//go:build !testhooks

package routing

// TestHookMark marks the route of a test hook. In the production build it holds nothing, so a
// declaration that marks its route does not compile without the tag testhooks.
type TestHookMark struct{}

// Marked is false for every route of the production build.
func (TestHookMark) Marked() bool { return false }

func (TestHookMark) servedAt(string, int) (string, bool) { return "", false }
