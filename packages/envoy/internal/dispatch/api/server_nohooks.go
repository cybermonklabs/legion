//go:build !testhooks

package api

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

// serverHooks is empty: the production build's server holds no test hook's state (server.hooks).
type serverHooks struct{}
