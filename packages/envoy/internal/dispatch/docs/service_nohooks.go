//go:build !testhooks

package docs

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

func (TestHooks) state() *testHooks { return nil }

type quiesceState struct{}

func (*quiesceState) active() bool { return false }
