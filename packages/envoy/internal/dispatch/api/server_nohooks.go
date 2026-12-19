//go:build !testhooks

package api

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

// everyRouteDeps answers Deps{}: the production build's table is every route it declares, with no
// test hook to turn on (see the testhooks build's twin).
func everyRouteDeps() Deps { return Deps{} }

// serverHooks is empty: the production build's server holds no test hook's state (server.hooks).
type serverHooks struct{}
