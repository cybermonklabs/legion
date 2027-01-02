//go:build !testhooks

package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	githubroutes "github.com/sjawhar/envoy/internal/dispatch/github/routes"
)

var gitHubHooksServed []string

func gitHubHookDeps(core.Deps) githubroutes.HookDeps { return githubroutes.HookDeps{} }
