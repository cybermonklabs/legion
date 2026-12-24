//go:build !testhooks

package docs

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks). The
// testhooks build's twin carries the switch.
type TestHooks struct{}

type quiesceState struct{}

func (*quiesceState) active() bool { return false }
