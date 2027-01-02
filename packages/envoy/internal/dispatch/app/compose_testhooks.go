//go:build testhooks

package app

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

// ComposedDepsForTest is what a server over modules is built with.
func ComposedDepsForTest(modules []Module, deps core.Deps) core.Deps {
	return Build(modules, deps).serverDeps()
}
