//go:build !testhooks

package docs

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks). The
// testhooks build's twin carries the switch.
type TestHooks struct{}

// quiesceState is empty: the production build has no Quiesce. The testhooks build's twin is set
// while Quiesce runs.
type quiesceState struct{}

// active answers false: no Quiesce runs.
func (*quiesceState) active() bool { return false }
