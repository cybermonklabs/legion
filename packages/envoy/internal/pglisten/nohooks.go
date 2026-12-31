//go:build !testhooks

package pglisten

type hubTestHooks struct{}

func (*hubTestHooks) connected() {}

func (*hubTestHooks) lost() {}
