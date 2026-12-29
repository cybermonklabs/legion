//go:build !testhooks

package api

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

func everyRouteDeps() Deps { return Deps{} }

type serverHooks struct{}

func (*server) wireDeliveryCommitHook() {}
