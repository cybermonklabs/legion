//go:build !testhooks

package routes

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// HookDeps is empty in a build that holds no test hook.
type HookDeps struct{}

func (*Handlers) testHookBindings() []routing.Binding { return nil }

type snippetTestHooks struct{}

func (*snippetTestHooks) beforeClaimWait(string) {}

func (*snippetTestHooks) afterCompare() {}
