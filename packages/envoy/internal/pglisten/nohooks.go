//go:build !testhooks

package pglisten

type hubTestHooks struct{}

func (*hubTestHooks) beforeRun(*Listener) {}

func (*hubTestHooks) afterRun() {}
